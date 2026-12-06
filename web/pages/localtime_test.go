package pages

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// The stamp goes into attributes and the fallback into text, so neither may
// carry markup. The values are server data, but a test keeps the escaping on
// the hand-built element.
func TestLocalStampEscapesItsValues(t *testing.T) {
	var b bytes.Buffer
	component := localStamp(`2026"><script>x</script>`, `"><b>`, `<i>fallback</i>`)
	if err := component.Render(context.Background(), &b); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := b.String()
	if strings.Contains(got, "<script>") || strings.Contains(got, "<b>") ||
		strings.Contains(got, "<i>") {
		t.Errorf("value was not escaped: %s", got)
	}
	if !strings.Contains(got, `datetime="2026&#34;&gt;&lt;script&gt;x&lt;/script&gt;"`) {
		t.Errorf("datetime attribute = %s", got)
	}
}
