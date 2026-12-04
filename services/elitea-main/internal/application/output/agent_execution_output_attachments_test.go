package output

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAcceptedOutputAttachments_KeepsValidAndDropsMalformed(t *testing.T) {
	validChunk := json.RawMessage(`[{"type":"text","text":"Generated summary.csv","elitea_attachment":{"bucket":"chat-attachments","name":"conv/skill-out/a/summary.csv","item_id":"60000000-0000-5000-8000-000000000001","needs_content_extraction":false}}]`)
	good := AgentExecutionOutputAttachment{
		ItemID:         "60000000-0000-5000-8000-000000000001",
		Name:           "conv/skill-out/a/summary.csv",
		Bucket:         "chat-attachments",
		AttachmentType: "file",
		Content:        validChunk,
		MediaType:      "text/csv",
		SizeBytes:      128,
		SHA256:         strings.Repeat("a", 64),
	}
	badUUID := good
	badUUID.ItemID = "not-a-uuid"
	badSHA := good
	badSHA.ItemID = "60000000-0000-5000-8000-000000000002"
	badSHA.SHA256 = "not-hex"
	badContent := good
	badContent.ItemID = "60000000-0000-5000-8000-000000000003"
	badContent.Content = json.RawMessage(`{}`)

	accepted := AcceptedAgentExecutionOutputAttachments([]AgentExecutionOutputAttachment{good, badUUID, badSHA, badContent})
	if len(accepted) != 1 || accepted[0].ItemID != good.ItemID {
		t.Fatalf("expected 1 valid output attachment, got %+v", accepted)
	}
}
