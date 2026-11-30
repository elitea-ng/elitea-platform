package pipelinelimits

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	// CodeDBNodeInvalid is a DB Action node (`type: db`) whose YAML shape,
	// bounds, SQL lexical checks, or referenced rule is refused at save or start time.
	CodeDBNodeInvalid = "PIPELINE_DB_NODE_INVALID"

	dbMaxRawNodeBytes  = 64 * 1024
	dbMaxStatements    = 16
	dbMaxStatementSize = 64 * 1024
	dbMaxParams        = 100
	dbMaxInlineRows    = 1_000
	dbMaxArtifactRows  = 100_000
	dbMaxInputKeys     = 64
	dbMaxRuleNameBytes = 128
	dbMaxDollarTagLen  = 63
)

var (
	dbOperationPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
	dbStateKeyPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// DBNodeStatement captures one frozen SQL statement and its parameter count.
type DBNodeStatement struct {
	SQL        string
	ParamCount int
}

// DBNodeOperation identifies one `type: db` node, its rule name, mode, and statements.
type DBNodeOperation struct {
	NodeID     string
	Operation  string
	Mode       string
	Statements []DBNodeStatement
}

// UnknownDBOperationRefusal returns a readable 400 refusal when a DB node names
// a rule that does not exist in the project.
func UnknownDBOperationRefusal(nodeID, operation string) error {
	return &apierr.APIError{
		Status: http.StatusBadRequest,
		Code:   CodeDBNodeInvalid,
		Message: fmt.Sprintf(
			"Node %s references DB action rule %s, which does not exist in this project. Create or select an existing rule under Settings → DB actions before saving.",
			quoted(nodeID), quoted(operation),
		),
	}
}

// DisabledDBOperationRefusal returns a readable 400 refusal when a DB node names
// a rule that is disabled in the project.
func DisabledDBOperationRefusal(nodeID, operation string) error {
	return &apierr.APIError{
		Status: http.StatusBadRequest,
		Code:   CodeDBNodeInvalid,
		Message: fmt.Sprintf(
			"Node %s references DB action rule %s, which is disabled in this project. Enable the rule under Settings → DB actions or select an enabled rule before saving.",
			quoted(nodeID), quoted(operation),
		),
	}
}

// DBOperationModeRefusal returns a readable 400 refusal when a write-mode DB node
// references a read-only DB action rule.
func DBOperationModeRefusal(nodeID, operation string) error {
	return &apierr.APIError{
		Status: http.StatusBadRequest,
		Code:   CodeDBNodeInvalid,
		Message: fmt.Sprintf(
			"Node %s runs in write mode, but DB action rule %s is read-only. Use a write-enabled rule or switch the node to read mode before saving.",
			quoted(nodeID), quoted(operation),
		),
	}
}

// DBOperationSQLRefusal returns a readable 400 refusal when a DB node's SQL
// fails dialect-aware single-statement, placeholder, or read-only checks.
func DBOperationSQLRefusal(nodeID, reason string) error {
	return &apierr.APIError{
		Status:  http.StatusBadRequest,
		Code:    CodeDBNodeInvalid,
		Message: fmt.Sprintf("Node %s is not a valid DB node: %s", quoted(nodeID), reason),
	}
}

// ValidateDBNodeAgainstRule checks one extracted DB node against its resolved
// project rule's dialect and mode (write ceiling + dialect-aware SQL admission).
func ValidateDBNodeAgainstRule(op DBNodeOperation, dialect, ruleMode string) error {
	if op.Mode == "write" && ruleMode != "write" {
		return DBOperationModeRefusal(op.NodeID, op.Operation)
	}
	for i, stmt := range op.Statements {
		if reason := validateDBSQL(stmt.SQL, dialect, op.Mode, stmt.ParamCount); reason != "" {
			return DBOperationSQLRefusal(op.NodeID, fmt.Sprintf("statement %d: %s", i+1, reason))
		}
	}
	return nil
}

// DBNodeOperations extracts every top-level `type: db` node in instructions.
// Returns nil when the YAML has no DB nodes.
func DBNodeOperations(instructions string) ([]DBNodeOperation, error) {
	if len(instructions) > MaxInstructionsBytes {
		return nil, ErrInstructionsTooLarge
	}
	var document yaml.Node
	if yaml.NewDecoder(strings.NewReader(instructions)).Decode(&document) != nil || len(document.Content) != 1 {
		return nil, nil
	}
	root := aliased(document.Content[0])
	if root.Kind != yaml.MappingNode {
		return nil, nil
	}
	var ops []DBNodeOperation
	for i := 0; i+1 < len(root.Content); i += 2 {
		rootKey := aliased(root.Content[i])
		if rootKey.Tag == "!!merge" {
			if mergeIntroducesDBNodes(aliased(root.Content[i+1]), 0) {
				return nil, dbNodeRefusal(nil, "YAML merge keys are not allowed with DB nodes.")
			}
			continue
		}
		if rootKey.Value != "nodes" {
			continue
		}
		nodes := aliased(root.Content[i+1])
		if nodes.Kind != yaml.SequenceNode {
			continue
		}
		for _, raw := range nodes.Content {
			node := aliased(raw)
			if node.Kind != yaml.MappingNode {
				continue
			}
			var nodeID, nodeType, operation, mode string
			var statements []DBNodeStatement
			var hasMerge, mergeHasDB bool
			for j := 0; j+1 < len(node.Content); j += 2 {
				keyNode := aliased(node.Content[j])
				v := aliased(node.Content[j+1])
				if keyNode.Tag == "!!merge" {
					hasMerge = true
					if mergeHasDBType(v, 0) {
						mergeHasDB = true
					}
					continue
				}
				switch keyNode.Value {
				case "id":
					if s, ok := graphIDScalar(v); ok {
						nodeID = s
					}
				case "type":
					nodeType, _ = stringScalar(v)
				case "operation":
					operation, _ = stringScalar(v)
				case "mode":
					mode, _ = stringScalar(v)
				case "statements":
					if v.Kind == yaml.SequenceNode {
						for _, rawStmt := range v.Content {
							stmt := aliased(rawStmt)
							if stmt.Kind != yaml.MappingNode {
								continue
							}
							var sqlText string
							var paramCount int
							for k := 0; k+1 < len(stmt.Content); k += 2 {
								sk := aliased(stmt.Content[k]).Value
								sv := aliased(stmt.Content[k+1])
								switch sk {
								case "sql":
									sqlText, _ = stringScalar(sv)
								case "params":
									if sv.Kind == yaml.SequenceNode {
										paramCount = len(sv.Content)
									}
								}
							}
							statements = append(statements, DBNodeStatement{SQL: sqlText, ParamCount: paramCount})
						}
					}
				}
			}
			if (nodeType == "db" || mergeHasDB) && hasMerge {
				return nil, dbNodeRefusal(nil, "YAML merge keys are not allowed on DB nodes.")
			}
			if nodeType == "db" && operation != "" {
				if mode == "" {
					mode = "read"
				}
				ops = append(ops, DBNodeOperation{
					NodeID:     nodeID,
					Operation:  operation,
					Mode:       mode,
					Statements: statements,
				})
			}
		}
	}
	return ops, nil
}

func mergeHasDBType(node *yaml.Node, depth int) bool {
	if node == nil || depth > 8 {
		return false
	}
	node = aliased(node)
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := aliased(node.Content[i])
			v := aliased(node.Content[i+1])
			if k.Tag == "!!merge" && mergeHasDBType(v, depth+1) {
				return true
			}
			if k.Value == "type" {
				if t, ok := stringScalar(v); ok && t == "db" {
					return true
				}
			}
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if mergeHasDBType(item, depth+1) {
				return true
			}
		}
	}
	return false
}

func mergeIntroducesDBNodes(node *yaml.Node, depth int) bool {
	if node == nil || depth > 8 {
		return false
	}
	node = aliased(node)
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := aliased(node.Content[i])
			v := aliased(node.Content[i+1])
			if k.Tag == "!!merge" && mergeIntroducesDBNodes(v, depth+1) {
				return true
			}
			if k.Value == "nodes" && v.Kind == yaml.SequenceNode {
				for _, entry := range v.Content {
					if mergeHasDBType(entry, depth+1) {
						return true
					}
				}
			}
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if mergeIntroducesDBNodes(item, depth+1) {
				return true
			}
		}
	}
	return false
}

func dbNodeRefusal(id *yaml.Node, reason string) error {
	return &apierr.APIError{
		Status:  http.StatusBadRequest,
		Code:    CodeDBNodeInvalid,
		Message: fmt.Sprintf("%s is not a valid DB node: %s", nodeLabel(id), reason),
	}
}

func checkDBStrictMappingKeys(id *yaml.Node, section string, m *yaml.Node) error {
	seen := make(map[string]bool, len(m.Content)/2)
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := aliased(m.Content[i])
		if k.Tag == "!!merge" {
			return dbNodeRefusal(id, fmt.Sprintf("YAML merge keys are not allowed in %s.", section))
		}
		if seen[k.Value] {
			return dbNodeRefusal(id, fmt.Sprintf("duplicate field %q is not allowed in %s.", k.Value, section))
		}
		seen[k.Value] = true
	}
	return nil
}

func checkDBNodes(rawNodes []*yaml.Node) error {
	for _, raw := range rawNodes {
		node := aliased(raw)
		if node.Kind != yaml.MappingNode {
			continue
		}
		all := make(map[string]*yaml.Node, len(node.Content)/2)
		var hasDup, hasMerge, mergeHasDB bool
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode := aliased(node.Content[i])
			valNode := aliased(node.Content[i+1])
			if keyNode.Tag == "!!merge" {
				hasMerge = true
				if mergeHasDBType(valNode, 0) {
					mergeHasDB = true
				}
				continue
			}
			k := keyNode.Value
			if _, dup := all[k]; dup {
				hasDup = true
			}
			all[k] = valNode
		}
		nodeType, _ := stringScalar(all["type"])
		if nodeType != "db" && !mergeHasDB {
			continue
		}
		idNode := all["id"]
		if hasMerge {
			return dbNodeRefusal(idNode, "YAML merge keys are not allowed on DB nodes.")
		}
		if hasDup {
			return dbNodeRefusal(idNode, "duplicate fields are not allowed on DB nodes.")
		}
		encoded, err := yaml.Marshal(node)
		if err != nil || len(encoded) > dbMaxRawNodeBytes {
			return dbNodeRefusal(idNode, fmt.Sprintf("node YAML exceeds the %d KiB limit.", dbMaxRawNodeBytes/1024))
		}
		if err := validateDBNodeFields(idNode, all); err != nil {
			return err
		}
	}
	return nil
}

func validateDBNodeFields(id *yaml.Node, fields map[string]*yaml.Node) error {
	for key := range fields {
		switch key {
		case "id", "type", "operation", "mode", "statements", "result", "input", "output", "transition", "settings":
		default:
			return dbNodeRefusal(id, fmt.Sprintf("field %q is not allowed on DB nodes.", key))
		}
	}
	op, ok := stringScalar(fields["operation"])
	if !ok || len(op) > dbMaxRuleNameBytes || !dbOperationPattern.MatchString(op) {
		return dbNodeRefusal(id, "operation must name a valid project DB action rule.")
	}
	mode := "read"
	if modeNode, exists := fields["mode"]; exists {
		var modeOK bool
		mode, modeOK = stringScalar(modeNode)
		if !modeOK || (mode != "read" && mode != "write") {
			return dbNodeRefusal(id, "mode must be 'read' or 'write'.")
		}
	}
	if err := validateDBStatements(id, mode, fields["statements"]); err != nil {
		return err
	}
	if err := validateDBResult(id, mode, fields["result"]); err != nil {
		return err
	}
	if inputNode, exists := fields["input"]; exists {
		if inputNode == nil || inputNode.Kind != yaml.SequenceNode || len(inputNode.Content) > dbMaxInputKeys {
			return dbNodeRefusal(id, fmt.Sprintf("input must be a list of at most %d state variable names.", dbMaxInputKeys))
		}
		seen := make(map[string]bool, len(inputNode.Content))
		for _, entry := range inputNode.Content {
			key, ok := stringScalar(aliased(entry))
			if !ok || !dbStateKeyPattern.MatchString(key) || seen[key] {
				return dbNodeRefusal(id, "input keys must be unique valid state variable names.")
			}
			seen[key] = true
		}
	}
	outputNode := fields["output"]
	if outputNode == nil || outputNode.Kind != yaml.SequenceNode || len(outputNode.Content) != 1 {
		return dbNodeRefusal(id, "output must declare exactly one state variable.")
	}
	outKey, ok := stringScalar(aliased(outputNode.Content[0]))
	if !ok || !dbStateKeyPattern.MatchString(outKey) || isReservedDBOutputKey(outKey) {
		return dbNodeRefusal(id, "output must name a valid non-reserved state variable.")
	}
	if trans := fields["transition"]; present(trans) {
		target, ok := graphIDScalar(trans)
		if !ok || (target != "END" && !graphID.MatchString(target)) {
			return dbNodeRefusal(id, "transition must be a valid node id or END.")
		}
	}
	return nil
}

func validateDBStatements(id *yaml.Node, mode string, stmtsNode *yaml.Node) error {
	if stmtsNode == nil || stmtsNode.Kind != yaml.SequenceNode || len(stmtsNode.Content) == 0 {
		return dbNodeRefusal(id, "statements must be a non-empty list.")
	}
	if mode == "read" && len(stmtsNode.Content) != 1 {
		return dbNodeRefusal(id, "read mode requires exactly one statement.")
	}
	if mode == "write" && len(stmtsNode.Content) > dbMaxStatements {
		return dbNodeRefusal(id, fmt.Sprintf("write mode supports at most %d statements per transaction.", dbMaxStatements))
	}
	for _, raw := range stmtsNode.Content {
		stmt := aliased(raw)
		if stmt.Kind != yaml.MappingNode {
			return dbNodeRefusal(id, "each statement must be a mapping with sql and optional params.")
		}
		if err := checkDBStrictMappingKeys(id, "statement", stmt); err != nil {
			return err
		}
		var sqlNode, paramsNode *yaml.Node
		for i := 0; i+1 < len(stmt.Content); i += 2 {
			k := aliased(stmt.Content[i]).Value
			v := aliased(stmt.Content[i+1])
			switch k {
			case "sql":
				sqlNode = v
			case "params":
				paramsNode = v
			default:
				return dbNodeRefusal(id, fmt.Sprintf("unknown field %q in statement.", k))
			}
		}
		sqlText, ok := stringScalar(sqlNode)
		if !ok || strings.TrimSpace(sqlText) == "" {
			return dbNodeRefusal(id, "each statement requires non-empty sql text.")
		}
		if len(sqlText) > dbMaxStatementSize {
			return dbNodeRefusal(id, fmt.Sprintf("statement sql exceeds the %d KiB limit.", dbMaxStatementSize/1024))
		}
		for i := 0; i < len(sqlText); i++ {
			b := sqlText[i]
			if b == 0 || (b < 0x20 && b != '\t' && b != '\n' && b != '\r') || b == 0x7f {
				return dbNodeRefusal(id, "statement sql contains disallowed control characters.")
			}
		}
		if paramsNode != nil {
			if paramsNode.Kind != yaml.SequenceNode || len(paramsNode.Content) > dbMaxParams {
				return dbNodeRefusal(id, fmt.Sprintf("params must be a list of at most %d parameter bindings.", dbMaxParams))
			}
			for _, rawParam := range paramsNode.Content {
				param := aliased(rawParam)
				if param.Kind != yaml.MappingNode {
					return dbNodeRefusal(id, "each param must be a mapping with from and type.")
				}
				if err := checkDBStrictMappingKeys(id, "param", param); err != nil {
					return err
				}
				var fromVal, typeVal string
				for j := 0; j+1 < len(param.Content); j += 2 {
					pk := aliased(param.Content[j]).Value
					pv := aliased(param.Content[j+1])
					switch pk {
					case "from":
						fromVal, _ = stringScalar(pv)
					case "type":
						typeVal, _ = stringScalar(pv)
					default:
						return dbNodeRefusal(id, fmt.Sprintf("unknown field %q in param.", pk))
					}
				}
				if !dbStateKeyPattern.MatchString(fromVal) {
					return dbNodeRefusal(id, "each param 'from' must be a valid state variable name.")
				}
				if !validDBParamType(typeVal) {
					return dbNodeRefusal(id, "each param 'type' must be one of text, int8, numeric, bool, timestamptz, date, uuid, json.")
				}
			}
		}
	}
	return nil
}

func validateDBResult(id *yaml.Node, mode string, resNode *yaml.Node) error {
	if !present(resNode) {
		return nil
	}
	if resNode.Kind != yaml.MappingNode {
		return dbNodeRefusal(id, "result must be a mapping.")
	}
	if err := checkDBStrictMappingKeys(id, "result", resNode); err != nil {
		return err
	}
	var resMode string
	var maxRows *int64
	for i := 0; i+1 < len(resNode.Content); i += 2 {
		k := aliased(resNode.Content[i]).Value
		v := aliased(resNode.Content[i+1])
		switch k {
		case "mode":
			var ok bool
			resMode, ok = stringScalar(v)
			if !ok {
				return dbNodeRefusal(id, "result.mode must be a string.")
			}
		case "max_rows":
			var ok bool
			maxRows, ok = optionalInt(v)
			if !ok {
				return dbNodeRefusal(id, "result.max_rows must be an integer.")
			}
		default:
			return dbNodeRefusal(id, fmt.Sprintf("unknown field %q in result.", k))
		}
	}
	if mode == "write" {
		if resMode != "affected_counts" {
			return dbNodeRefusal(id, "write-mode DB nodes must use result.mode 'affected_counts'.")
		}
		if maxRows != nil {
			return dbNodeRefusal(id, "write-mode DB nodes cannot specify result.max_rows.")
		}
		return nil
	}
	switch resMode {
	case "rows":
		if maxRows != nil && (*maxRows < 1 || *maxRows > dbMaxInlineRows) {
			return dbNodeRefusal(id, fmt.Sprintf("result.max_rows for rows mode must be between 1 and %d.", dbMaxInlineRows))
		}
	case "first_row", "scalar":
		if maxRows != nil {
			return dbNodeRefusal(id, "result.max_rows is only allowed for 'rows' mode.")
		}
	case "artifact":
		return dbNodeRefusal(id, "read-mode result.mode 'artifact' is not supported yet; use rows, first_row, or scalar.")
	default:
		return dbNodeRefusal(id, "read-mode result.mode must be rows, first_row, or scalar.")
	}
	return nil
}

func validDBParamType(t string) bool {
	switch t {
	case "text", "int8", "numeric", "bool", "timestamptz", "date", "uuid", "json":
		return true
	default:
		return false
	}
}

func isReservedDBOutputKey(key string) bool {
	if strings.HasPrefix(key, "__elitea_") {
		return true
	}
	switch key {
	case "input", "messages", "output", "result", "router_output", "elitea_response",
		"printer_output", "state_types", "context_info", "hitl_decisions", "hitl_interrupt",
		"parallel_tasks", "_pipeline_blocked", "session_id", "thread_id", "execution_finished",
		"chat_history", "node_errors":
		return true
	default:
		return false
	}
}

// validateDBSQL mirrors Rust `admit_db_statement` for save-time dialect validation.
func validateDBSQL(sql, dialect, mode string, paramCount int) string {
	if len(sql) > dbMaxStatementSize {
		return "exceeds the 64 KiB statement limit."
	}
	if sql == "" {
		return "statement SQL must not be empty."
	}
	isPG := dialect == "postgres"
	isMySQL := dialect == "mysql"
	if !isPG && !isMySQL {
		return "unsupported SQL dialect."
	}

	n := len(sql)
	cursor := 0
	hasToken := false
	terminalSemicolon := false
	firstKeyword := ""
	prevWasDot := false
	prevKeyword := ""
	pgIndices := make(map[int]struct{})
	mysqlPlaceholders := 0
	readOnlyViolation := false
	writeForbiddenViolation := false

	for i := 0; i < n; i++ {
		ch := sql[i]
		if ch == 0 || (ch < 0x20 && ch != '\t' && ch != '\n' && ch != '\r') || ch == 0x7f {
			return "statement SQL contains disallowed control characters."
		}
	}

	for cursor < n {
		b := sql[cursor]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			cursor++
			continue
		}
		if cursor+1 < n && b == '-' && sql[cursor+1] == '-' {
			cursor += 2
			for cursor < n && sql[cursor] != '\n' && sql[cursor] != '\r' {
				cursor++
			}
			continue
		}
		if isMySQL && b == '#' {
			cursor++
			for cursor < n && sql[cursor] != '\n' && sql[cursor] != '\r' {
				cursor++
			}
			continue
		}
		if cursor+1 < n && b == '/' && sql[cursor+1] == '*' {
			if cursor+2 < n && (sql[cursor+2] == '!' || sql[cursor+2] == '+') {
				return "optimizer hints and conditional comments are not allowed."
			}
			next, ok := skipDBBlockComment(sql, cursor+2, isPG)
			if !ok {
				return "unterminated block comment."
			}
			cursor = next
			continue
		}
		if terminalSemicolon {
			return "only one SQL statement per entry is allowed."
		}
		if b == ';' {
			if !hasToken {
				return "empty statement."
			}
			terminalSemicolon = true
			cursor++
			continue
		}
		if isPG && (b == 'e' || b == 'E') && cursor+1 < n && sql[cursor+1] == '\'' {
			next, ok := skipDBQuoted(sql, cursor+2, '\'', true)
			if !ok {
				return "unterminated string literal."
			}
			cursor = next
			hasToken = true
			prevWasDot = false
			prevKeyword = ""
			continue
		}
		if isPG && (b == 'u' || b == 'U') && cursor+2 < n && sql[cursor+1] == '&' && sql[cursor+2] == '"' {
			next, ok := skipDBQuoted(sql, cursor+3, '"', false)
			if !ok {
				return "unterminated quoted identifier."
			}
			cursor = next
			hasToken = true
			prevWasDot = false
			prevKeyword = ""
			continue
		}
		if b == '\'' || b == '"' {
			next, ok := skipDBQuoted(sql, cursor+1, b, isMySQL)
			if !ok {
				return "unterminated quoted literal."
			}
			cursor = next
			hasToken = true
			prevWasDot = false
			prevKeyword = ""
			continue
		}
		if isMySQL && b == '`' {
			next, ok := skipDBQuoted(sql, cursor+1, '`', false)
			if !ok {
				return "unterminated backtick identifier."
			}
			cursor = next
			hasToken = true
			prevWasDot = false
			prevKeyword = ""
			continue
		}
		if isPG && b == '$' {
			if delim, next, errMsg := parsePGDollarDelimiter(sql, cursor); errMsg != "" {
				return errMsg
			} else if delim != "" {
				after, ok := skipPGDollarQuoted(sql, next, delim)
				if !ok {
					return "unterminated dollar-quoted string."
				}
				cursor = after
				hasToken = true
				prevWasDot = false
				prevKeyword = ""
				continue
			}
			if cursor+1 < n && sql[cursor+1] >= '0' && sql[cursor+1] <= '9' {
				start := cursor + 1
				end := start
				for end < n && sql[end] >= '0' && sql[end] <= '9' {
					end++
				}
				if end < n && isSQLIdentContinue(sql[end]) {
					return "malformed positional placeholder."
				}
				idx, err := strconv.Atoi(sql[start:end])
				if err != nil || idx < 1 || idx > dbMaxParams {
					return "placeholder index out of range."
				}
				pgIndices[idx] = struct{}{}
				cursor = end
				hasToken = true
				prevWasDot = false
				prevKeyword = ""
				continue
			}
		}
		if isMySQL && b == '?' {
			mysqlPlaceholders++
			cursor++
			hasToken = true
			prevWasDot = false
			prevKeyword = ""
			continue
		}
		if isSQLIdentStart(b) {
			start := cursor
			cursor++
			for cursor < n && isSQLIdentContinue(sql[cursor]) {
				cursor++
			}
			lower := strings.ToLower(sql[start:cursor])
			if firstKeyword == "" {
				firstKeyword = lower
			}
			if !prevWasDot {
				if prevKeyword == "into" && (lower == "outfile" || lower == "dumpfile") {
					readOnlyViolation = true
					writeForbiddenViolation = true
				}
				if mode == "read" {
					if isDBDMLOrDDL(lower) && (lower == "call" || !nextNonWSIs(sql, cursor, '(')) {
						readOnlyViolation = true
					}
					if prevKeyword == "for" && (lower == "update" || lower == "share" || lower == "no" || lower == "key") {
						readOnlyViolation = true
					}
				} else if isDBWriteForbiddenKeyword(lower) && (lower == "call" || !nextNonWSIs(sql, cursor, '(')) {
					writeForbiddenViolation = true
				}
			}
			prevKeyword = lower
			prevWasDot = false
			hasToken = true
			continue
		}
		prevWasDot = b == '.'
		if b != '.' {
			prevKeyword = ""
		}
		hasToken = true
		cursor++
	}

	if !hasToken || firstKeyword == "" {
		return "statement SQL contains no tokens."
	}
	if isDBTxOrSessionControl(firstKeyword) {
		return "explicit transaction or session control statements are not allowed."
	}
	if mode == "read" {
		if readOnlyViolation || (firstKeyword != "select" && firstKeyword != "with" && firstKeyword != "values" && firstKeyword != "table") {
			return "read-mode statements cannot perform DML or DDL."
		}
	} else {
		if writeForbiddenViolation || !isDBWriteAllowedFirstKeyword(firstKeyword) {
			return "write-mode statements must be transactional DML (INSERT, UPDATE, DELETE, MERGE, REPLACE, or WITH) without DDL or server commands."
		}
	}
	if isPG {
		if len(pgIndices) != paramCount {
			return fmt.Sprintf("PostgreSQL placeholders (%d) must match params count (%d).", len(pgIndices), paramCount)
		}
		for i := 1; i <= paramCount; i++ {
			if _, ok := pgIndices[i]; !ok {
				return fmt.Sprintf("PostgreSQL placeholder $%d is missing.", i)
			}
		}
	} else if mysqlPlaceholders != paramCount {
		return fmt.Sprintf("MySQL placeholders (%d) must match params count (%d).", mysqlPlaceholders, paramCount)
	}
	return ""
}

func skipDBBlockComment(sql string, cursor int, nested bool) (int, bool) {
	depth := 1
	n := len(sql)
	for cursor < n {
		if cursor+1 < n && sql[cursor] == '*' && sql[cursor+1] == '/' {
			depth--
			cursor += 2
			if depth == 0 {
				return cursor, true
			}
			continue
		}
		if nested && cursor+1 < n && sql[cursor] == '/' && sql[cursor+1] == '*' {
			depth++
			cursor += 2
			continue
		}
		cursor++
	}
	return cursor, false
}

func skipDBQuoted(sql string, cursor int, quote byte, escapeBackslash bool) (int, bool) {
	n := len(sql)
	for cursor < n {
		b := sql[cursor]
		if escapeBackslash && b == '\\' {
			if cursor+1 >= n {
				return cursor, false
			}
			cursor += 2
			continue
		}
		if b == quote {
			if cursor+1 < n && sql[cursor+1] == quote {
				cursor += 2
				continue
			}
			return cursor + 1, true
		}
		cursor++
	}
	return cursor, false
}

func parsePGDollarDelimiter(sql string, start int) (string, int, string) {
	n := len(sql)
	cursor := start + 1
	if cursor < n && sql[cursor] == '$' {
		return sql[start : cursor+1], cursor + 1, ""
	}
	if cursor >= n || !isSQLIdentStart(sql[cursor]) {
		return "", 0, ""
	}
	cursor++
	for cursor < n && (isASCIIAlnum(sql[cursor]) || sql[cursor] == '_') {
		if cursor-start > dbMaxDollarTagLen {
			return "", 0, "dollar-quote tag exceeds maximum length."
		}
		cursor++
	}
	if cursor >= n || sql[cursor] != '$' {
		return "", 0, ""
	}
	return sql[start : cursor+1], cursor + 1, ""
}

func skipPGDollarQuoted(sql string, cursor int, delim string) (int, bool) {
	idx := strings.Index(sql[cursor:], delim)
	if idx < 0 {
		return len(sql), false
	}
	return cursor + idx + len(delim), true
}

func isSQLIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '@'
}

func isSQLIdentContinue(b byte) bool {
	return isSQLIdentStart(b) || (b >= '0' && b <= '9') || b == '$'
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func nextNonWSIs(sql string, cursor int, want byte) bool {
	for cursor < len(sql) {
		b := sql[cursor]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			cursor++
			continue
		}
		return b == want
	}
	return false
}

func isDBTxOrSessionControl(kw string) bool {
	switch kw {
	case "begin", "commit", "rollback", "savepoint", "release", "start",
		"set", "reset", "use", "lock", "unlock", "prepare", "deallocate", "discard", "xa":
		return true
	default:
		return false
	}
}

func isDBWriteAllowedFirstKeyword(kw string) bool {
	switch kw {
	case "insert", "update", "delete", "merge", "replace", "with":
		return true
	default:
		return false
	}
}

func isDBWriteForbiddenKeyword(kw string) bool {
	switch kw {
	case "create", "alter", "drop", "truncate", "rename", "grant", "revoke",
		"vacuum", "reindex", "cluster", "refresh",
		"copy", "load", "call", "execute", "xa", "shutdown", "install", "uninstall", "flush":
		return true
	default:
		return false
	}
}

func isDBDMLOrDDL(kw string) bool {
	switch kw {
	case "insert", "update", "delete", "merge", "replace", "create", "alter", "drop",
		"truncate", "grant", "revoke", "copy", "call", "do", "vacuum", "reindex",
		"cluster", "refresh", "rename", "load", "execute", "xa", "shutdown", "install", "uninstall", "flush":
		return true
	default:
		return false
	}
}

// dbStatementsParamFromKeys returns every `statements[*].params[*].from` state
// key referenced by a DB Action node.
func dbStatementsParamFromKeys(stmts *yaml.Node) []string {
	if stmts == nil || stmts.Kind != yaml.SequenceNode {
		return nil
	}
	var keys []string
	for _, rawStmt := range stmts.Content {
		stmt := aliased(rawStmt)
		if stmt == nil || stmt.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(stmt.Content); i += 2 {
			if aliased(stmt.Content[i]).Value != "params" {
				continue
			}
			params := aliased(stmt.Content[i+1])
			if params == nil || params.Kind != yaml.SequenceNode {
				continue
			}
			for _, rawParam := range params.Content {
				param := aliased(rawParam)
				if param == nil || param.Kind != yaml.MappingNode {
					continue
				}
				for j := 0; j+1 < len(param.Content); j += 2 {
					if aliased(param.Content[j]).Value == "from" {
						if v, ok := stringScalar(aliased(param.Content[j+1])); ok && v != "" {
							keys = append(keys, v)
						}
					}
				}
			}
		}
	}
	return keys
}

// dbStatementsReferenceStateKey reports whether a DB Action node's
// `statements[*].params[*].from` bindings reference target. Used by C4 fan-out
// boundary isolation checks.
func dbStatementsReferenceStateKey(stmts *yaml.Node, target string) bool {
	for _, key := range dbStatementsParamFromKeys(stmts) {
		if key == target {
			return true
		}
	}
	return false
}
