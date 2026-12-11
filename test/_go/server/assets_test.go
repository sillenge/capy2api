package server

import (
	"testing"
	"testing/fstest"
)

func TestRenderAssetPartials(t *testing.T) {
	files := fstest.MapFS{
		"index.html":        {Data: []byte(`<main>{{template "panel.html"}}</main>`)},
		"views/panel.html":  {Data: []byte(`{{template "button.html"}}`)},
		"views/button.html": {Data: []byte(`<button>提交</button>`)},
		"style.css":         {Data: []byte(`{{template "base.css"}}{{template "theme.css"}}`)},
		"styles/base.css":   {Data: []byte(`body{color:black}`)},
		"styles/theme.css":  {Data: []byte(`body{color:white}`)},
	}
	for _, tt := range []struct{ entry, partials, expected, required string }{
		{"index.html", "views/*.html", `<main><button>提交</button></main>`, "views/button.html"},
		{"style.css", "styles/*.css", `body{color:black}body{color:white}`, "styles/theme.css"},
	} {
		t.Run(tt.entry, func(t *testing.T) {
			output, err := renderAsset(files, tt.entry, tt.partials)
			if err != nil || string(output) != tt.expected {
				t.Fatalf("renderAsset() = %q, %v", output, err)
			}
			delete(files, tt.required)
			if _, err := renderAsset(files, tt.entry, tt.partials); err == nil {
				t.Fatalf("missing %s must fail at startup", tt.required)
			}
		})
	}
}
