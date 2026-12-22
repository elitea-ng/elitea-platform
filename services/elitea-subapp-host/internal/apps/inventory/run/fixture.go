package run

// The fixture runner: the real merge, source check, composition and upload
// over a canned knowledge graph.
//
// RUNNER=fixture is for a stack that must exercise the whole ingest → land →
// read path — the facade's source expansion and callback minting, this host's
// admission, composition and artifact upload, the bucket, and whatever browser
// screen reads the graph back — without the engine's dependency closure, a
// repository to clone or a model to extract entities with. It is Inventory's
// half of what internal/apps/deepwiki/run/fixture.go does for DeepWiki, and it
// exists for the same reason: the E2E stack has no engine image.
//
// WHAT IS CANNED IS ONLY WHAT THE ENGINE WOULD HAVE COMPUTED. The graph below
// is a constant; everything around it is production code. `run_ingestion`
// still refuses a body with no expanded source (CheckSource), still composes
// through ComposeResultObjects, and still uploads through the request's own
// artifact transport, so a test can predict every key that lands:
// graph.json, sources_status.json and one .ingestion-checkpoint-<source>.json.
//
// DETERMINISM IS THE POINT. A browser journey asserts on entity names, counts
// and object keys, so nothing here reads a clock, a random source or the
// filesystem. What varies with the request is only what the request decides:
// the source label an ingestion reports, the bucket the objects land in, and
// whether a read answers markdown or JSON (`output_format`, the legacy
// switch every read tool carries).
//
// THERE IS A SECOND FIXTURE RUNNER, in Rust
// (services/elitea-inventory-engine/src/fixture.rs), reached over the engine
// socket when a stack runs the sidecar with ELITEA_INVENTORY_RUNNER=fixture.
// The two are held to the same goldens (conformance/provider/fixtures/
// inventory/, fixture_parity_test.go here and tests/conformance.rs there).
// This one is the richer of the two on purpose: it is the one a browser
// journey reads.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

// FixtureEntity is one node of the canned graph, in the shape the legacy
// handlers emit: the retrieval tools return `id`, `name`, `type`, `layer` and
// the citation's `source_toolkit`, and `get_entity_content` returns `content`.
type FixtureEntity struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Layer    string `json:"layer"`
	Source   string `json:"source_toolkit"`
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

// FixtureRelation is one edge, `source` → `target` under a relation type.
type FixtureRelation struct {
	From string `json:"source"`
	To   string `json:"target"`
	Type string `json:"relation_type"`
}

// FixtureEntities is the canned graph's nodes.
//
// Two source toolkits, three types and two layers, because every read tool
// below groups by one of those three and a graph with one of each cannot tell
// a correct grouping from a constant. `service.checkout` is deliberately the
// only entity with more than one inbound edge — it is what impact_analysis and
// get_entity_neighbors have something to say about.
var FixtureEntities = []FixtureEntity{
	{
		ID: "code:checkout-service", Name: "CheckoutService", Type: "class",
		Layer: "application", Source: "code", FilePath: "src/checkout/service.py",
		Content: "class CheckoutService:\n    \"\"\"Places an order.\"\"\"\n",
	},
	{
		ID: "code:place-order", Name: "place_order", Type: "function",
		Layer: "application", Source: "code", FilePath: "src/checkout/service.py",
		Content: "def place_order(cart):\n    return Order(cart)\n",
	},
	{
		ID: "code:order-model", Name: "Order", Type: "class",
		Layer: "domain", Source: "code", FilePath: "src/checkout/models.py",
		Content: "class Order:\n    items: list\n",
	},
	{
		ID: "code:payment-client", Name: "PaymentClient", Type: "class",
		Layer: "infrastructure", Source: "code", FilePath: "src/payments/client.py",
		Content: "class PaymentClient:\n    def charge(self, order): ...\n",
	},
	{
		ID: "docs:checkout-guide", Name: "Checkout guide", Type: "document",
		Layer: "documentation", Source: "docs", FilePath: "docs/checkout.md",
		Content: "# Checkout guide\n\nThe checkout service places an order.\n",
	},
	{
		ID: "docs:payments-guide", Name: "Payments guide", Type: "document",
		Layer: "documentation", Source: "docs", FilePath: "docs/payments.md",
		Content: "# Payments guide\n\nPayment is charged after the order lands.\n",
	},
}

// FixtureRelations is the canned graph's edges. The last two cross a source
// boundary, which is the only thing get_cross_source_relations can report.
var FixtureRelations = []FixtureRelation{
	{From: "code:checkout-service", To: "code:place-order", Type: "defines"},
	{From: "code:place-order", To: "code:order-model", Type: "returns"},
	{From: "code:place-order", To: "code:payment-client", Type: "calls"},
	{From: "docs:checkout-guide", To: "code:checkout-service", Type: "documents"},
	{From: "docs:payments-guide", To: "code:payment-client", Type: "documents"},
}

// FixturePresets are the two named ingestion presets the preset tools report.
var FixturePresets = map[string]string{
	"code":          "Parsers for source files, one entity per class and function.",
	"documentation": "Markdown and text files, one entity per document.",
}

// FixtureSteps is what each fixture tool emits before it answers, down the one
// channel the SPI has. A tool with no entry uses fixtureReadSteps: a read is
// two steps everywhere, and listing thirty identical entries would only invite
// them to drift.
var FixtureSteps = map[string][]string{
	"run_ingestion": {
		"Building the source toolkit",
		"Reading the source files",
		"Extracting entities",
		"Linking relations",
		"Detecting communities",
		"Writing graph.json",
	},
	"remove_source_entities": {"Finding the source's entities", "Rewriting the graph"},
	"rebuild_indices":        {"Reading the graph", "Rebuilding the indices"},
	"normalize_types":        {"Reading the graph", "Normalising the entity types"},
	"smart_normalize_types":  {"Reading the graph", "Normalising the entity types"},
	"cleanup_cache":          {"Reading the cache", "Removing the stale entries"},
	"import_graph":           {"Reading the graph document", "Checking the graph document"},
	"export_graph":           {"Reading the graph", "Writing graph.json"},
	"investigate":            {"Planning the investigation", "Reading the graph", "Writing the answer"},
}

var fixtureReadSteps = []string{"Loading the graph", "Reading the graph"}

// SourceLabelFor names the source an ingestion ran against, derived from the
// EXPANDED source object the facade put in the body — `{type}:{id}` — so the
// label a test predicts is the one the request asked for rather than a
// constant that would pass with the expansion missing.
//
// CheckSource has already refused a body with no source object by the time any
// of this runs, so the fallback is reachable only for a source that carries
// neither field.
func SourceLabelFor(params Params) string {
	source := object(params["source"])
	kind := strings.TrimSpace(str(source["type"]))
	id := strings.TrimSpace(fmt.Sprint(firstTruthy(source["id"], source["toolkit_id"], "")))
	switch {
	case kind != "" && id != "":
		return kind + ":" + id
	case kind != "":
		return kind
	case id != "":
		return id
	default:
		return "fixture-source"
	}
}

// FixtureGraph is the graph document `run_ingestion` writes, for one source
// label. The `_metadata` block is what the read tools would have loaded.
func FixtureGraph(sourceLabel string) pyObject {
	nodes := make([]any, 0, len(FixtureEntities))
	for _, entity := range FixtureEntities {
		nodes = append(nodes, pyObject{
			{"id", entity.ID}, {"name", entity.Name}, {"type", entity.Type},
			{"layer", entity.Layer}, {"file_path", entity.FilePath},
			{"citations", []any{pyObject{{"source_toolkit", entity.Source}, {"file_path", entity.FilePath}}}},
		})
	}
	edges := make([]any, 0, len(FixtureRelations))
	for _, relation := range FixtureRelations {
		edges = append(edges, pyObject{
			{"source", relation.From}, {"target", relation.To}, {"relation_type", relation.Type},
		})
	}
	return pyObject{
		{"nodes", nodes},
		{"edges", edges},
		{"_metadata", pyObject{
			{"fixture", true},
			{"schema_version", 1},
			{"source_toolkits", fixtureSourceNames()},
			{"ingested_source", sourceLabel},
			{"node_count", len(FixtureEntities)},
			{"edge_count", len(FixtureRelations)},
		}},
	}
}

// fixtureSourceNames are the citation sources, in a stable order.
func fixtureSourceNames() []string {
	seen := map[string]bool{}
	var names []string
	for _, entity := range FixtureEntities {
		if !seen[entity.Source] {
			seen[entity.Source] = true
			names = append(names, entity.Source)
		}
	}
	sort.Strings(names)
	return names
}

// FixtureTools is the canned tool table: one entry per name EngineTools()
// serves, so a fixture host advertises and serves exactly what an engine host
// does. A test compares the two sets — a tool the engine serves and this does
// not would make a browser journey pass against the engine and fail here, or
// worse, the other way round.
func FixtureTools(step time.Duration) map[string]Tool {
	handlers := fixtureHandlers()
	tools := map[string]Tool{}
	for _, name := range EngineTools() {
		handler, ok := handlers[name]
		if !ok {
			// Deliberately not a panic and not a silent omission: the tool is
			// admitted, so it must answer, and a fixture that has nothing to
			// say about it says exactly that.
			handler = fixtureUnwritten(name)
		}
		tools[name] = pacedFixture(name, step, handler)
	}
	return tools
}

// fixtureFunc answers one call from the merged parameters.
type fixtureFunc func(family, tool string, params Params) map[string]any

// pacedFixture wraps a handler with the progress the SPI streams and the stop
// checkpoint that makes a cancel land mid-run rather than after the answer.
func pacedFixture(name string, step time.Duration, handler fixtureFunc) Tool {
	return func(ctx context.Context, arguments map[string]any, tc *spi.Context) (map[string]any, error) {
		steps, ok := FixtureSteps[name]
		if !ok {
			steps = fixtureReadSteps
		}
		for _, progress := range steps {
			if err := tc.Checkpoint(); err != nil {
				return nil, err
			}
			if err := tc.Thinking(ctx, progress); err != nil {
				return nil, err
			}
			if step > 0 {
				select {
				case <-time.After(step):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		}
		return handler(str(arguments["family"]), str(arguments["tool"]), object(arguments["params"])), nil
	}
}

func fixtureUnwritten(name string) fixtureFunc {
	return func(string, string, Params) map[string]any {
		return map[string]any{
			"success": false,
			"error": "the fixture runner has no canned answer for '" + name +
				"'; run this deployment against the engine",
			"error_category": "resource_not_found",
		}
	}
}

// ---------------------------------------------------------------------------
// the answers
// ---------------------------------------------------------------------------

// fixtureHandlers maps every served tool onto its canned answer. Written out
// name by name rather than defaulted, so a tool that gains a handler in the
// engine and none here is visible in this table instead of answering something
// generic that reads like a real result.
func fixtureHandlers() map[string]fixtureFunc {
	return map[string]fixtureFunc{
		// ── ingestion ──────────────────────────────────────────────────────
		"run_ingestion":          fixtureRunIngestion,
		"remove_source_entities": fixtureRemoveSourceEntities,

		// ── graph management ───────────────────────────────────────────────
		"list_ingested_sources": fixtureListIngestedSources,
		"list_graphs":           fixtureListGraphs,
		"load_graph":            fixtureLoadGraph,
		"get_graph_info":        fixtureGraphInfo,

		// ── retrieval ──────────────────────────────────────────────────────
		"search_graph":               fixtureSearch,
		"search_knowledge_graph":     fixtureSearch,
		"get_entity":                 fixtureEntity,
		"get_entity_details":         fixtureEntity,
		"get_entity_content":         fixtureEntityContent,
		"get_entities_by_ids":        fixtureEntitiesByIDs,
		"get_related_entities":       fixtureRelated,
		"get_entity_neighbors":       fixtureRelated,
		"get_subgraph":               fixtureSubgraph,
		"impact_analysis":            fixtureImpact,
		"get_cross_source_relations": fixtureCrossSource,
		"get_stats":                  fixtureStats,
		"list_entities_by_type":      fixtureByType,
		"list_entities_by_layer":     fixtureByLayer,
		"list_entities_by_source":    fixtureBySource,
		"list_entity_types":          fixtureEntityTypes,
		"query_graph":                fixtureQueryGraph,
		"investigate":                fixtureInvestigate,
		"read_file":                  fixtureReadFile,
		"search_code":                fixtureSearchCode,

		// ── presets ────────────────────────────────────────────────────────
		"list_presets":    fixtureListPresets,
		"get_preset_info": fixturePresetInfo,

		// ── cache ──────────────────────────────────────────────────────────
		"get_cache_stats": fixtureCacheStats,
		"cleanup_cache":   fixtureCleanupCache,

		// ── status ─────────────────────────────────────────────────────────
		"get_ingestion_status": fixtureIngestionStatus,
		"get_sources_status":   fixtureSourcesStatus,
		"get_index_status":     fixtureIndexStatus,

		// ── maintenance ────────────────────────────────────────────────────
		"normalize_types":       fixtureNormalizeTypes,
		"smart_normalize_types": fixtureNormalizeTypes,
		"rebuild_indices":       fixtureRebuildIndices,

		// ── graph transfer ─────────────────────────────────────────────────
		"import_graph": fixtureImportGraph,
		"export_graph": fixtureExportGraph,
	}
}

// fixtureEstimate is what `run_ingestion` with `estimate_only` answers: the
// twelve files the canned ingestion reports, and the native engine's default
// confirmation threshold (#3889). It writes nothing, as the engine's
// estimate writes nothing.
func fixtureEstimate(label string) map[string]any {
	return map[string]any{
		"source": label, "branch": "main",
		"file_patterns": nil, "exclude_patterns": nil,
		"files_selected": 12, "files": 12, "unchanged_files": 0,
		"bytes": 48000, "model_files": 12, "chunks": 60, "model_calls": 132,
		"threshold":             map[string]any{"files": 2000, "chunks": 20000},
		"confirmation_required": false,
	}
}

func fixtureRunIngestion(_, _ string, params Params) map[string]any {
	label := SourceLabelFor(params)
	if Truthy(params["estimate_only"]) {
		return fixtureAnswer(params, fixtureEstimate(label), fmt.Sprintf(
			"Estimate for source %s (branch main): 12 files to read (46.8 KB, 0 unchanged), "+
				"60 chunks for the model, at most 132 model calls.", label))
	}
	graph := pyDumps(FixtureGraph(label))
	status := pyDumps(pyObject{{"sources", []any{pyObject{
		{"source", label},
		{"status", "completed"},
		{"entity_count", len(FixtureEntities)},
		{"relation_count", len(FixtureRelations)},
	}}}})
	checkpoint := pyDumps(pyObject{{"source", label}, {"stage", "completed"}, {"files_processed", 12}})
	return map[string]any{
		"success": true,
		"result": fmt.Sprintf(
			"Ingestion completed for %s: %d entities, %d relations from %d files.",
			label, len(FixtureEntities), len(FixtureRelations), 12),
		"artifacts": []any{
			map[string]any{"name": "graph.json", "type": "application/json", "data": graph},
			map[string]any{"name": "sources_status.json", "type": "application/json", "data": status},
			map[string]any{
				"name": ".ingestion-checkpoint-" + label + ".json",
				"type": "application/json", "data": checkpoint,
			},
		},
	}
}

func fixtureRemoveSourceEntities(_, _ string, params Params) map[string]any {
	// `toolkit_id` FIRST, because that is the argument the descriptor declares
	// for this tool. The other two are what the legacy handler also accepted.
	label := strings.TrimSpace(str(firstTruthy(
		params["toolkit_id"], params["source_toolkit"], params["source"], "")))
	if label == "" {
		label = SourceLabelFor(params)
	}
	removed := 0
	for _, entity := range FixtureEntities {
		if entity.Source == label {
			removed++
		}
	}
	return fixtureAnswer(params, map[string]any{
		"source": label, "removed_entities": removed,
	}, fmt.Sprintf("Removed %d entities contributed by %s.", removed, label))
}

func fixtureListIngestedSources(_, _ string, params Params) map[string]any {
	var rows []any
	var text strings.Builder
	names := fixtureSourceNames()
	fmt.Fprintf(&text, "# Ingested Sources (%d)\n\n", len(names))
	for _, name := range names {
		entities, relations := 0, 0
		for _, entity := range FixtureEntities {
			if entity.Source == name {
				entities++
			}
		}
		for _, relation := range FixtureRelations {
			if fixtureSourceOf(relation.From) == name {
				relations++
			}
		}
		rows = append(rows, map[string]any{
			"source_toolkit": name, "entity_count": entities, "relation_count": relations,
		})
		fmt.Fprintf(&text, "- **%s**: %d entities, %d relations\n", name, entities, relations)
	}
	return fixtureAnswer(params,
		map[string]any{"sources": rows, "total_sources": len(names)}, text.String())
}

func fixtureListGraphs(_, _ string, params Params) map[string]any {
	name := fixtureGraphName(params)
	return fixtureAnswer(params, map[string]any{
		"graphs": []any{map[string]any{"name": name, "size": 4096}},
		"bucket": ResolveBucket(params),
	}, fmt.Sprintf("# Available Graphs in '%s'\n\n- **%s** (4.0 KB)\n", ResolveBucket(params), name))
}

func fixtureLoadGraph(_, _ string, params Params) map[string]any {
	name := fixtureGraphName(params)
	return fixtureAnswer(params, map[string]any{
		"graph_name": name, "node_count": len(FixtureEntities), "edge_count": len(FixtureRelations),
	}, fmt.Sprintf("Loaded graph: %s\nNodes: %d, Edges: %d",
		name, len(FixtureEntities), len(FixtureRelations)))
}

func fixtureGraphInfo(_, _ string, params Params) map[string]any {
	name := fixtureGraphName(params)
	return fixtureAnswer(params, map[string]any{
		"path":            ResolveBucket(params) + "/" + name + "/graph.json",
		"node_count":      len(FixtureEntities),
		"edge_count":      len(FixtureRelations),
		"source_toolkits": fixtureSourceNames(),
	}, fmt.Sprintf("# Graph %s\n\nNodes: %d\nEdges: %d\nSources: %s\n",
		name, len(FixtureEntities), len(FixtureRelations),
		strings.Join(fixtureSourceNames(), ", ")))
}

func fixtureSearch(_, _ string, params Params) map[string]any {
	query := strings.ToLower(strings.TrimSpace(
		str(firstTruthy(params["query"], params["search_query"], params["question"], ""))))
	matches := fixtureMatch(query)
	rows := make([]any, 0, len(matches))
	var text strings.Builder
	fmt.Fprintf(&text, "# Results for %s (%d)\n\n", pyRepr(query), len(matches))
	for _, entity := range matches {
		rows = append(rows, fixtureEntityRow(entity))
		fmt.Fprintf(&text, "- **%s** (%s, %s) — %s\n",
			entity.Name, entity.Type, entity.Layer, entity.FilePath)
	}
	return fixtureAnswer(params,
		map[string]any{"query": query, "results": rows, "total": len(matches)}, text.String())
}

func fixtureEntity(_, _ string, params Params) map[string]any {
	entity, found := fixtureLookup(fixtureEntityRef(params))
	if !found {
		return fixtureNotFound(params, "entity")
	}
	return fixtureAnswer(params, fixtureEntityRow(entity),
		fmt.Sprintf("# %s\n\n- id: %s\n- type: %s\n- layer: %s\n- source: %s\n- file: %s\n",
			entity.Name, entity.ID, entity.Type, entity.Layer, entity.Source, entity.FilePath))
}

func fixtureEntityContent(_, _ string, params Params) map[string]any {
	entity, found := fixtureLookup(fixtureEntityRef(params))
	if !found {
		return fixtureNotFound(params, "entity")
	}
	return fixtureAnswer(params,
		map[string]any{"id": entity.ID, "file_path": entity.FilePath, "content": entity.Content},
		fmt.Sprintf("```\n%s```\n", entity.Content))
}

func fixtureEntitiesByIDs(_, _ string, params Params) map[string]any {
	var rows []any
	var missing []any
	for _, raw := range fixtureList(params["entity_ids"], params["ids"]) {
		id := strings.TrimSpace(fmt.Sprint(raw))
		if entity, found := fixtureLookup(id); found {
			rows = append(rows, fixtureEntityRow(entity))
			continue
		}
		missing = append(missing, id)
	}
	return fixtureAnswer(params,
		map[string]any{"entities": rows, "missing": missing},
		fmt.Sprintf("Found %d of %d entities.", len(rows), len(rows)+len(missing)))
}

func fixtureRelated(_, _ string, params Params) map[string]any {
	id := fixtureEntityRef(params)
	if _, found := fixtureLookup(id); !found {
		return fixtureNotFound(params, "entity")
	}
	var rows []any
	var text strings.Builder
	fmt.Fprintf(&text, "# Neighbours of %s\n\n", id)
	for _, relation := range FixtureRelations {
		switch id {
		case relation.From:
			rows = append(rows, map[string]any{
				"entity_id": relation.To, "relation_type": relation.Type, "direction": "outgoing"})
			fmt.Fprintf(&text, "- %s → %s (%s)\n", id, relation.To, relation.Type)
		case relation.To:
			rows = append(rows, map[string]any{
				"entity_id": relation.From, "relation_type": relation.Type, "direction": "incoming"})
			fmt.Fprintf(&text, "- %s ← %s (%s)\n", id, relation.From, relation.Type)
		}
	}
	return fixtureAnswer(params,
		map[string]any{"entity_id": id, "related": rows, "total": len(rows)}, text.String())
}

// fixtureSubgraph is get_subgraph (#3970): breadth first from the seeds
// (`seeds`, else the entities a `query` matches) over both directions, at most
// `depth` (1–3) hops, the seeds first in their order, then by hop, then
// degree (most edges first), then id, and cut at `max_nodes` (default 500, at
// most 2,000). The answer has the native engine's keys and edge shape
// (`type`, `properties`). The canned graph applies no type, layer, relation
// or source filter.
func fixtureSubgraph(_, _ string, params Params) map[string]any {
	var seeds []string
	named := fixtureList(params["seeds"])
	if text, ok := params["seeds"].(string); ok && strings.TrimSpace(text) != "" {
		for _, part := range strings.Split(text, ",") {
			named = append(named, part)
		}
	}
	missing := []any{}
	for _, raw := range named {
		id := strings.TrimSpace(fmt.Sprint(raw))
		if id == "" {
			continue
		}
		if entity, found := fixtureLookup(id); found {
			seeds = append(seeds, entity.ID)
		} else {
			missing = append(missing, id)
		}
	}
	if len(seeds) == 0 && len(missing) == 0 {
		if query := strings.ToLower(strings.TrimSpace(str(params["query"]))); query != "" {
			for _, entity := range fixtureMatch(query) {
				seeds = append(seeds, entity.ID)
			}
		}
	}
	depth := min(max(fixtureInt(params["depth"], 1), 1), 3)
	maxNodes := min(max(fixtureInt(params["max_nodes"], 500), 1), 2000)
	degree := func(id string) int {
		count := 0
		for _, relation := range FixtureRelations {
			if relation.From == id || relation.To == id {
				count++
			}
		}
		return count
	}
	hop := map[string]int{}
	var order []string
	for _, id := range seeds {
		if _, seen := hop[id]; !seen {
			hop[id] = 0
			order = append(order, id)
		}
	}
	frontier := append([]string(nil), order...)
	for level := 1; level <= depth; level++ {
		var next []string
		for _, id := range frontier {
			for _, relation := range FixtureRelations {
				other := ""
				switch id {
				case relation.From:
					other = relation.To
				case relation.To:
					other = relation.From
				default:
					continue
				}
				if _, seen := hop[other]; !seen {
					hop[other] = level
					order = append(order, other)
					next = append(next, other)
				}
			}
		}
		frontier = next
	}
	seedAt := map[string]int{}
	for i, id := range order {
		if hop[id] == 0 {
			seedAt[id] = i
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if hop[a] != hop[b] {
			return hop[a] < hop[b]
		}
		if hop[a] == 0 {
			return seedAt[a] < seedAt[b]
		}
		if degree(a) != degree(b) {
			return degree(a) > degree(b)
		}
		return a < b
	})
	reachable := len(order)
	if len(order) > maxNodes {
		order = order[:maxNodes]
	}
	kept := map[string]bool{}
	nodes := make([]any, 0, len(order))
	hops := map[string]any{}
	for _, id := range order {
		kept[id] = true
		hops[id] = hop[id]
		if entity, found := fixtureLookup(id); found {
			nodes = append(nodes, fixtureEntityRow(entity))
		}
	}
	edges := make([]any, 0, len(FixtureRelations))
	for _, relation := range FixtureRelations {
		if kept[relation.From] && kept[relation.To] {
			edges = append(edges, map[string]any{
				"source": relation.From, "target": relation.To, "type": relation.Type,
				"properties": map[string]any{}})
		}
	}
	keptSeeds, droppedSeeds := []any{}, []any{}
	for _, id := range seeds {
		if _, isSeed := seedAt[id]; !isSeed {
			continue
		}
		if kept[id] {
			keptSeeds = append(keptSeeds, id)
		} else {
			droppedSeeds = append(droppedSeeds, id)
		}
		delete(seedAt, id)
	}
	return fixtureAnswer(params, map[string]any{
		"nodes": nodes, "edges": edges, "hops": hops, "seeds": keptSeeds,
		"dropped_seeds": droppedSeeds, "missing": missing, "max_nodes": maxNodes,
		"total_nodes": len(nodes), "total_edges": len(edges),
		"truncated": reachable > len(order), "reachable_total": reachable, "revision": 0,
	}, fmt.Sprintf("# Subgraph (%d of %d reachable nodes, %d edges)\n", len(nodes), reachable, len(edges)))
}

// fixtureInt reads an integer parameter as JSON decodes it (a float64 or a
// json.Number) or as a numeric string; anything else is the default.
func fixtureInt(value any, fallback int) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return parsed
		}
	}
	return fallback
}

func fixtureImpact(_, _ string, params Params) map[string]any {
	id := fixtureEntityRef(params)
	if _, found := fixtureLookup(id); !found {
		return fixtureNotFound(params, "entity")
	}
	// Everything that reaches the entity, transitively: what a change to it
	// would be felt by. One pass is enough for a graph this shape, but the
	// closure is computed rather than listed so a change to FixtureRelations
	// cannot leave a stale answer behind.
	affected := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, relation := range FixtureRelations {
			if relation.To != id && !affected[relation.To] {
				continue
			}
			if !affected[relation.From] {
				affected[relation.From] = true
				changed = true
			}
		}
	}
	ids := make([]string, 0, len(affected))
	for candidate := range affected {
		ids = append(ids, candidate)
	}
	sort.Strings(ids)
	rows := make([]any, 0, len(ids))
	for _, candidate := range ids {
		rows = append(rows, candidate)
	}
	return fixtureAnswer(params,
		map[string]any{"entity_id": id, "impacted": rows, "total": len(rows)},
		fmt.Sprintf("# Impact of %s\n\n%d entities depend on it: %s\n",
			id, len(ids), strings.Join(ids, ", ")))
}

func fixtureCrossSource(_, _ string, params Params) map[string]any {
	var rows []any
	var text strings.Builder
	text.WriteString("# Cross-source relations\n\n")
	for _, relation := range FixtureRelations {
		from, to := fixtureSourceOf(relation.From), fixtureSourceOf(relation.To)
		if from == to || from == "" || to == "" {
			continue
		}
		rows = append(rows, map[string]any{
			"source": relation.From, "target": relation.To,
			"relation_type": relation.Type, "from_source": from, "to_source": to,
		})
		fmt.Fprintf(&text, "- %s (%s) → %s (%s) [%s]\n",
			relation.From, from, relation.To, to, relation.Type)
	}
	return fixtureAnswer(params,
		map[string]any{"relations": rows, "total": len(rows)}, text.String())
}

func fixtureStats(_, _ string, params Params) map[string]any {
	byType := fixtureCount(func(e FixtureEntity) string { return e.Type })
	byLayer := fixtureCount(func(e FixtureEntity) string { return e.Layer })
	return fixtureAnswer(params, map[string]any{
		"node_count":        len(FixtureEntities),
		"edge_count":        len(FixtureRelations),
		"entities_by_type":  byType,
		"entities_by_layer": byLayer,
		"source_toolkits":   fixtureSourceNames(),
	}, fmt.Sprintf("# Graph statistics\n\nNodes: %d\nEdges: %d\nTypes: %d\nLayers: %d\n",
		len(FixtureEntities), len(FixtureRelations), len(byType), len(byLayer)))
}

func fixtureByType(_, _ string, params Params) map[string]any {
	return fixtureFiltered(params, "entity_type",
		func(e FixtureEntity) string { return e.Type })
}

func fixtureByLayer(_, _ string, params Params) map[string]any {
	return fixtureFiltered(params, "layer",
		func(e FixtureEntity) string { return e.Layer })
}

func fixtureBySource(_, _ string, params Params) map[string]any {
	return fixtureFiltered(params, "source_toolkit",
		func(e FixtureEntity) string { return e.Source })
}

func fixtureEntityTypes(_, _ string, params Params) map[string]any {
	counts := fixtureCount(func(e FixtureEntity) string { return e.Type })
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Strings(names)
	var text strings.Builder
	text.WriteString("# Entity types\n\n")
	for _, name := range names {
		fmt.Fprintf(&text, "- **%s**: %d\n", name, counts[name])
	}
	return fixtureAnswer(params,
		map[string]any{"types": names, "counts": counts}, text.String())
}

func fixtureQueryGraph(_, _ string, params Params) map[string]any {
	query := strings.TrimSpace(str(firstTruthy(params["query"], params["question"], "")))
	matches := fixtureMatch(strings.ToLower(query))
	rows := make([]any, 0, len(matches))
	for _, entity := range matches {
		rows = append(rows, fixtureEntityRow(entity))
	}
	return fixtureAnswer(params,
		map[string]any{"query": query, "matches": rows, "total": len(matches)},
		fmt.Sprintf("# Query: %s\n\n%d matching entities.\n", query, len(matches)))
}

// fixtureInvestigate answers the document the engine's `investigate` does:
// `answer`, `entities` (ids, #3970), `duration_ms` and `citations`, each citation `{entity_name}` or
// `{source_toolkit, file_path}` (services/elitea-inventory-engine/src/
// investigate/mod.rs). Entities are cited by NAME, as the engine cites the
// identifiers an answer names, then each distinct source file once. The Rust
// fixture (services/elitea-inventory-engine/src/fixture.rs) answers the same.
func fixtureInvestigate(_, _ string, params Params) map[string]any {
	question := strings.TrimSpace(str(firstTruthy(params["question"], params["query"], "")))
	matches := fixtureMatch(strings.ToLower(question))
	citations := make([]any, 0, 2*len(matches))
	var files []any
	seenFiles := map[string]bool{}
	var lines strings.Builder
	for _, entity := range matches {
		citations = append(citations, map[string]any{"entity_name": entity.Name})
		if key := entity.Source + "\x00" + entity.FilePath; !seenFiles[key] {
			seenFiles[key] = true
			files = append(files, map[string]any{"source_toolkit": entity.Source, "file_path": entity.FilePath})
		}
		fmt.Fprintf(&lines, "- %s (%s)\n", entity.Name, entity.FilePath)
	}
	citations = append(citations, files...)
	// #3970: the cited entities by id (at most 50) and the run's wall time,
	// which a canned answer spends none of.
	entities := make([]any, 0, min(len(matches), 50))
	for _, entity := range matches[:min(len(matches), 50)] {
		entities = append(entities, entity.ID)
	}
	answer := fmt.Sprintf(
		"[fixture] Answer to %s, from the canned graph:\n\n%s",
		pyRepr(question), lines.String())
	return fixtureAnswer(params,
		map[string]any{
			"question": question, "answer": answer, "citations": citations,
			"entities": entities, "duration_ms": 0,
		}, answer)
}

// fixtureFile is one file of the canned sources: the content of every entity
// the graph cites in it, in graph order.
type fixtureFile struct{ source, path, content string }

// fixtureFiles are the canned sources' files, in the order the graph first
// cites them. The Rust fixture (services/elitea-inventory-engine/src/
// fixture.rs, `files`) builds the same list.
func fixtureFiles() []fixtureFile {
	var files []fixtureFile
	index := map[string]int{}
	for _, entity := range FixtureEntities {
		key := entity.Source + "\x00" + entity.FilePath
		at, seen := index[key]
		if !seen {
			at = len(files)
			index[key] = at
			files = append(files, fixtureFile{source: entity.Source, path: entity.FilePath})
		}
		files[at].content += entity.Content
	}
	return files
}

// fixtureReadFile answers the engine's direct `read_file` (#4008): the canned
// file at the path, numbered, as `source:path lines 1-N of N`. A path no
// canned source holds is answered in band, as the engine answers a file it
// cannot read: the model reads the reason.
func fixtureReadFile(_, _ string, params Params) map[string]any {
	path := strings.TrimSpace(str(firstTruthy(params["path"], params["file_path"], "")))
	if path == "" {
		return fixtureAnswer(params, map[string]any{"error": "read_file needs a path"}, "Error: read_file needs a path")
	}
	for _, file := range fixtureFiles() {
		if file.path != path {
			continue
		}
		lines := strings.Split(strings.TrimRight(file.content, "\n"), "\n")
		var text strings.Builder
		fmt.Fprintf(&text, "%s:%s lines 1-%d of %d\n", file.source, path, len(lines), len(lines))
		for index, line := range lines {
			fmt.Fprintf(&text, "%6d\t%s\n", index+1, line)
		}
		return fixtureAnswer(params,
			map[string]any{"source": file.source, "path": path, "content": file.content}, text.String())
	}
	message := fmt.Sprintf("Error: '%s' is not a file of any source", path)
	return fixtureAnswer(params, map[string]any{"error": message}, message)
}

// fixtureSearchCode answers the engine's direct `search_code` (#4008): the
// canned files' lines that contain the query, case-insensitively, as
// `source:path:line: text`.
func fixtureSearchCode(_, _ string, params Params) map[string]any {
	query := strings.ToLower(strings.TrimSpace(str(params["query"])))
	if query == "" {
		return fixtureAnswer(params, map[string]any{"error": "search_code needs a non-empty query"},
			"Error: search_code needs a non-empty query")
	}
	hits := []string{}
	for _, file := range fixtureFiles() {
		for index, line := range strings.Split(strings.TrimRight(file.content, "\n"), "\n") {
			if strings.Contains(strings.ToLower(line), query) {
				hits = append(hits, fmt.Sprintf("%s:%s:%d: %s", file.source, file.path, index+1, strings.TrimSpace(line)))
			}
		}
	}
	if len(hits) == 0 {
		return fixtureAnswer(params, map[string]any{"matches": hits}, fmt.Sprintf("No matches for '%s'.", query))
	}
	text := fmt.Sprintf("%d match(es) for '%s':\n%s", len(hits), query, strings.Join(hits, "\n"))
	return fixtureAnswer(params, map[string]any{"matches": hits}, text)
}

func fixtureListPresets(_, _ string, params Params) map[string]any {
	names := make([]string, 0, len(FixturePresets))
	for name := range FixturePresets {
		names = append(names, name)
	}
	sort.Strings(names)
	var text strings.Builder
	text.WriteString("# Presets\n\n")
	for _, name := range names {
		fmt.Fprintf(&text, "- **%s**: %s\n", name, FixturePresets[name])
	}
	return fixtureAnswer(params, map[string]any{"presets": names}, text.String())
}

func fixturePresetInfo(_, _ string, params Params) map[string]any {
	name := strings.TrimSpace(str(firstTruthy(params["preset"], params["preset_name"], "")))
	description, found := FixturePresets[name]
	if !found {
		return fixtureNotFound(params, "preset")
	}
	return fixtureAnswer(params,
		map[string]any{"preset": name, "description": description},
		fmt.Sprintf("# %s\n\n%s\n", name, description))
}

func fixtureCacheStats(_, _ string, params Params) map[string]any {
	return fixtureAnswer(params, map[string]any{
		"cached_graphs": 1, "cache_size_bytes": 4096, "hits": 0, "misses": 1,
	}, "# Cache\n\nGraphs: 1\nSize: 4.0 KB\n")
}

func fixtureCleanupCache(_, _ string, params Params) map[string]any {
	return fixtureAnswer(params,
		map[string]any{"removed_graphs": 1, "freed_bytes": 4096},
		"Removed 1 cached graph (4.0 KB).")
}

func fixtureIngestionStatus(_, _ string, params Params) map[string]any {
	return fixtureAnswer(params, map[string]any{
		"running": false, "last_status": "completed",
		"entity_count": len(FixtureEntities), "relation_count": len(FixtureRelations),
	}, "No ingestion is running. The last one completed.")
}

func fixtureSourcesStatus(_, _ string, params Params) map[string]any {
	rows := make([]any, 0, len(fixtureSourceNames()))
	var text strings.Builder
	text.WriteString("# Sources\n\n")
	for _, name := range fixtureSourceNames() {
		entities := 0
		for _, entity := range FixtureEntities {
			if entity.Source == name {
				entities++
			}
		}
		rows = append(rows, map[string]any{
			"source": name, "status": "completed", "entity_count": entities})
		fmt.Fprintf(&text, "- **%s**: completed, %d entities\n", name, entities)
	}
	return fixtureAnswer(params, map[string]any{"sources": rows}, text.String())
}

// fixtureIndexStatus is what `get_index_status` answers: the fixture graph
// was built from no commit, so each source says so.
func fixtureIndexStatus(_, _ string, params Params) map[string]any {
	rows := make([]any, 0, len(fixtureSourceNames()))
	var text strings.Builder
	text.WriteString("# Index status\n\n")
	for _, name := range fixtureSourceNames() {
		rows = append(rows, map[string]any{
			"source": name, "status": "completed", "commit_sha": nil, "indexed_at": nil, "indexed_branch": nil})
		fmt.Fprintf(&text, "- **%s**: completed, no commit recorded\n", name)
	}
	return fixtureAnswer(params, map[string]any{"sources": rows}, text.String())
}

func fixtureNormalizeTypes(_, _ string, params Params) map[string]any {
	counts := fixtureCount(func(e FixtureEntity) string { return e.Type })
	return fixtureAnswer(params,
		map[string]any{"normalized": 0, "types": counts},
		fmt.Sprintf("Types are already normalised: %d distinct types.", len(counts)))
}

func fixtureRebuildIndices(_, _ string, params Params) map[string]any {
	return fixtureAnswer(params,
		map[string]any{"indexed_entities": len(FixtureEntities)},
		fmt.Sprintf("Rebuilt the indices over %d entities.", len(FixtureEntities)))
}

// fixtureImportGraph checks the document the host read from the bucket and
// says plainly that nothing was stored: the fixture serves its canned graph,
// and an answer that claimed an import would be a success with nothing
// behind it.
func fixtureImportGraph(_, _ string, params Params) map[string]any {
	name := strings.TrimSpace(str(params["artifact_name"]))
	if name == "" {
		name = DefaultGraphArtifact
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(str(params[GraphDocumentParam])), &document); err != nil || document == nil {
		return map[string]any{
			"success":        false,
			"error":          "the graph document cannot be imported: it is not a JSON object",
			"error_category": "invalid_input",
		}
	}
	links, ok := document["links"].([]any)
	if !ok {
		links, _ = document["edges"].([]any)
	}
	nodes, _ := document["nodes"].([]any)
	var model any
	if metadata := object(document["_metadata"]); metadata != nil {
		if text, isText := metadata["embeddings_model"].(string); isText && text != "" {
			model = text
		}
	}
	return fixtureAnswer(params,
		map[string]any{"stored": false, "entities": len(nodes), "relations": len(links), "embeddings_model": model},
		fmt.Sprintf("Checked %s: %d entities and %d relations. The fixture runner serves its canned graph, so nothing was imported.",
			name, len(nodes), len(links)))
}

// fixtureExportGraph exports the canned graph, as the engine exports the
// stored one: graph.json as an artifact, for the host to upload.
// The answer is a summary of what goes to the bucket (the canned graph is not
// stored, so its revision is null); the document rides only as the artifact.
func fixtureExportGraph(_, _ string, params Params) map[string]any {
	graph := pyDumps(FixtureGraph(SourceLabelFor(params)))
	bucket := ResolveBucket(params)
	result := fixtureAnswer(params,
		map[string]any{
			"artifact": DefaultGraphArtifact, "bucket": bucket, "entities": len(FixtureEntities),
			"relations": len(FixtureRelations), "revision": nil, "size_bytes": len(graph),
		},
		fmt.Sprintf("Exported %d entities and %d relations to %s in bucket %s (%d bytes).",
			len(FixtureEntities), len(FixtureRelations), DefaultGraphArtifact, bucket, len(graph)))
	result["artifacts"] = []any{
		map[string]any{"name": DefaultGraphArtifact, "type": "application/json", "data": graph},
	}
	return result
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// fixtureAnswer is the legacy `output_format` switch: every read tool returns
// markdown by default and a JSON document when the caller asks for one. The
// engine's handlers all carry it, so a fixture that answered only one shape
// would let a caller depend on a format the engine does not give it.
func fixtureAnswer(params Params, document map[string]any, text string) map[string]any {
	if strings.EqualFold(strings.TrimSpace(str(params["output_format"])), "json") {
		encoded, _ := json.Marshal(document)
		return map[string]any{"success": true, "result": string(encoded)}
	}
	return map[string]any{"success": true, "result": text}
}

// fixtureNotFound is the refusal the engine gives for an id the graph does not
// hold. `resource_not_found`, which EngineError maps to the SPI's not-found
// category — a fixture that answered "success with an empty body" would let a
// caller ship a screen that renders a missing entity as an empty one.
func fixtureNotFound(params Params, what string) map[string]any {
	id := strings.TrimSpace(str(firstTruthy(
		params["entity_id"], params["entity_name"], params["entity"], params["id"],
		params["preset"], params["preset_name"], "")))
	return map[string]any{
		"success":        false,
		"error":          fmt.Sprintf("No %s %s in this graph.", what, pyRepr(id)),
		"error_category": "resource_not_found",
	}
}

// fixtureEntityRef is which entity a call is about, under every name the
// contract uses for it.
//
// `entity_name` IS THE DESCRIPTOR'S NAME for four of these tools — get_entity,
// get_entity_content, impact_analysis and get_related_entities all declare it
// — and this runner used to read only `entity_id`/`entity`/`id`. A caller that
// followed the descriptor got `resource_not_found` for an entity the graph
// holds, which reads on a screen as "no such entity" on the row the user just
// clicked. `get_entity_neighbors` declares `entity_id`, so both are read here
// and no caller has to know which tool it is talking to.
func fixtureEntityRef(params Params) string {
	return str(firstTruthy(
		params["entity_id"], params["entity_name"], params["entity"], params["id"], ""))
}

func fixtureEntityRow(entity FixtureEntity) map[string]any {
	return map[string]any{
		"id": entity.ID, "name": entity.Name, "type": entity.Type,
		"layer": entity.Layer, "source_toolkit": entity.Source,
		"file_path": entity.FilePath,
	}
}

func fixtureLookup(id string) (FixtureEntity, bool) {
	id = strings.TrimSpace(id)
	for _, entity := range FixtureEntities {
		if entity.ID == id || strings.EqualFold(entity.Name, id) {
			return entity, true
		}
	}
	return FixtureEntity{}, false
}

// fixtureMatch is substring matching over the id, the name and the file path.
// It is what the model is being asked for and is decidable without one — the
// same rule DeepWiki's fixture resolver applies. An empty query matches
// everything, because that is what a browser's first render sends.
func fixtureMatch(query string) []FixtureEntity {
	var matches []FixtureEntity
	for _, entity := range FixtureEntities {
		haystack := strings.ToLower(entity.ID + " " + entity.Name + " " + entity.FilePath)
		if query == "" || strings.Contains(haystack, query) {
			matches = append(matches, entity)
		}
	}
	return matches
}

func fixtureFiltered(params Params, key string, of func(FixtureEntity) string) map[string]any {
	wanted := strings.TrimSpace(str(firstTruthy(params[key], params["type"], params["value"], "")))
	rows := make([]any, 0, len(FixtureEntities))
	var text strings.Builder
	fmt.Fprintf(&text, "# Entities where %s = %s\n\n", key, pyRepr(wanted))
	for _, entity := range FixtureEntities {
		if wanted != "" && !strings.EqualFold(of(entity), wanted) {
			continue
		}
		rows = append(rows, fixtureEntityRow(entity))
		fmt.Fprintf(&text, "- **%s** (%s) — %s\n", entity.Name, of(entity), entity.FilePath)
	}
	return fixtureAnswer(params,
		map[string]any{key: wanted, "entities": rows, "total": len(rows)}, text.String())
}

func fixtureCount(of func(FixtureEntity) string) map[string]any {
	counts := map[string]any{}
	for _, entity := range FixtureEntities {
		key := of(entity)
		current, _ := counts[key].(int)
		counts[key] = current + 1
	}
	return counts
}

func fixtureSourceOf(id string) string {
	if entity, found := fixtureLookup(id); found {
		return entity.Source
	}
	return ""
}

func fixtureList(values ...any) []any {
	for _, value := range values {
		if list, ok := value.([]any); ok && len(list) > 0 {
			return list
		}
	}
	return nil
}

func fixtureGraphName(params Params) string {
	if name := strings.TrimSpace(str(firstTruthy(
		params["graph_name"], params["toolkit_configuration_graph_name"], ""))); name != "" {
		return name
	}
	return "inventory"
}

// NewFixtureRunner is the fixture table under the shared runner, pacing its
// progress by step, with the callback CA from the host's settings.
//
// No egress policy, for the reason NewEngineRunner states: Inventory reads its
// source through the SDK's toolkit and there is no request-supplied clone URL
// for a host-side allowlist to check.
func NewFixtureRunner(settings spi.Settings, step time.Duration) *Runner {
	return &Runner{
		RunnerName: "fixture",
		Tools:      FixtureTools(step),
		Artifacts:  ArtifactClientFrom(settings.Callback()),
		// The fixture serves one canned graph and stores none per tenant, so
		// a toolkit's or a project's graph deletion truthfully removes
		// nothing. Answering it (rather than refusing as an engine-less host)
		// lets toolkit deletion and project deprovisioning complete against
		// a fixture host.
		DeleteGraph:         fixtureDeleteGraph,
		DeleteProjectGraphs: fixtureDeleteProjectGraphs,
	}
}

// fixtureDeleteGraph is delete_graph on a host that stores no graph: nothing
// was there, so nothing was deleted.
func fixtureDeleteGraph(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
	return map[string]any{"success": true, "result": `{"deleted": false}`}, nil
}

// fixtureDeleteProjectGraphs is delete_project_graphs on a host that stores
// no graph: complete, with no toolkit removed and none busy.
func fixtureDeleteProjectGraphs(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
	return map[string]any{"success": true, "result": `{"complete": true, "toolkits": [], "busy_toolkits": [], "by_toolkit": []}`}, nil
}

// pyRepr is Python's repr() of a string, the quoting the Python engine — and
// the Rust engine that replaces it — writes into these answers: single quotes
// unless the text holds one and no double quote, backslash escapes for \\,
// \n, \r, \t and the quote, \xNN for other C0/C1 controls. Go's %q differs
// (always double quotes, \u escapes), and a fixture that quoted differently
// from the engine it stands in for would be a third answer to one question.
func pyRepr(text string) string {
	quote := '\''
	if strings.ContainsRune(text, '\'') && !strings.ContainsRune(text, '"') {
		quote = '"'
	}
	var out strings.Builder
	out.WriteRune(quote)
	for _, r := range text {
		switch {
		case r == '\\':
			out.WriteString(`\\`)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteString(`\t`)
		case r == quote:
			out.WriteRune('\\')
			out.WriteRune(r)
		case r <= 0x1f || (r >= 0x7f && r <= 0x9f):
			fmt.Fprintf(&out, `\x%02x`, r)
		default:
			out.WriteRune(r)
		}
	}
	out.WriteRune(quote)
	return out.String()
}
