package mcp

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinedraft"

func init() {
	registerPipelineBuilderRefDocs()
}

// registerPipelineBuilderRefDocs registers concise on-demand pipeline docs under
// builder_ref ("pipeline:...") so non-pipeline turns never pay pipeline schema tokens.
// The texts are in internal/domain/pipelinedraft, shared with the AI draft routes.
func registerPipelineBuilderRefDocs() {
	for _, topic := range pipelinedraft.DocTopics() {
		if doc, ok := pipelinedraft.LookupDoc(topic); ok {
			RegisterBuilderRefDoc(BuilderRefDoc{
				Topic:   "pipeline:" + doc.Topic,
				Title:   doc.Title,
				Summary: doc.Summary,
				Body:    doc.Body,
			})
		}
	}
}

func lookupPipelineDoc(topic string) (BuilderRefDoc, bool) {
	doc, ok := pipelinedraft.LookupDoc(topic)
	return BuilderRefDoc(doc), ok
}

func availablePipelineDocTopics() []string { return pipelinedraft.DocTopics() }
