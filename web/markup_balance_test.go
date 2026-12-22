package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every page and partial closes the blocks it opens with the same tag: a <details> closed with
// </div> once closed the centered container of the layout too, and the Compress page spread over
// the whole width of wide screens (#264).
func TestTemplatesCloseTheirBlocks(t *testing.T) {
	actions := regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	tags := regexp.MustCompile(`<(/?)(div|details|section|form|table|summary)\b`)
	for _, pattern := range []string{"../resources/pages/*.html", "../resources/partials/*.html", "../resources/layout.html"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			text := actions.ReplaceAllString(string(content), "")
			var open []string
			for _, match := range tags.FindAllStringSubmatchIndex(text, -1) {
				closing, name := text[match[2]:match[3]] == "/", text[match[4]:match[5]]
				line := strings.Count(text[:match[0]], "\n") + 1
				if !closing {
					open = append(open, name)
					continue
				}
				if len(open) == 0 || open[len(open)-1] != name {
					t.Errorf("%s: </%s> near line %d does not close the last block opened (%v)", filepath.Base(file), name, line, open)
					break
				}
				open = open[:len(open)-1]
			}
		}
	}
}
