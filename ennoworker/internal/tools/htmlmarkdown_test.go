package tools

import (
	"strings"
	"testing"
	"time"
)

func TestHTMLToMarkdownBasic(t *testing.T) {
	in := `<html><head><title>t</title></head><body><nav>menu</nav>` +
		`<p>Hello <b>world</b></p><script>evil()</script></body></html>`
	got, err := htmlToMarkdown(strings.NewReader(in))
	if err != nil {
		t.Fatalf("htmlToMarkdown: %v", err)
	}
	if !strings.Contains(got, "Hello") || !strings.Contains(got, "world") {
		t.Errorf("content lost: %q", got)
	}
	if strings.Contains(got, "menu") || strings.Contains(got, "evil") {
		t.Errorf("non-content subtree survived: %q", got)
	}
}

// TestHTMLToMarkdownPathologicalTextNodes pins GO-2026-6860: html.Parse used
// to merge adjacent text nodes with quadratic complexity. Each "&amp;"
// entity produces a separate text node during parsing, so this fixed-size
// input (~128 KiB, well under webFetchMaxBodyBytes) exercises the merge path
// at n=65536 nodes. The assertion is a bounded timeout, not a bare timing
// measurement: the fixed parser returns in milliseconds, while the quadratic
// behavior would exceed the bound by orders of magnitude. The test does not
// depend on the fix to be meaningful — it fails on the vulnerable version.
func TestHTMLToMarkdownPathologicalTextNodes(t *testing.T) {
	const n = 65536
	in := "<p>" + strings.Repeat("&amp;", n) + "</p>"

	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := htmlToMarkdown(strings.NewReader(in))
		done <- result{out, err}
	}()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("htmlToMarkdown on adjacent-text-node input: %v", r.err)
		}
		if !strings.Contains(r.out, "&") {
			t.Errorf("entity content lost: %q", r.out[:min(len(r.out), 80)])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("htmlToMarkdown did not return within 10s on 65536 adjacent text nodes " +
			"(GO-2026-6860 quadratic merge regression)")
	}
}
