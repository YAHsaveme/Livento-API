package assistant

import "testing"

func TestExtractResponseText(t *testing.T) {
	text, err := extractResponseText([]byte(`{"output":[{"content":[{"type":"output_text","text":"Xin chao"}]}]}`))
	if err != nil || text != "Xin chao" {
		t.Fatalf("extractResponseText() = %q, %v", text, err)
	}
}
