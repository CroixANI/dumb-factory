package panel

import (
	"embed"
	"encoding/base64"
	"html/template"
	"sync"
)

//go:embed panel.html factory-panel.css limits.css theme.js localize.js
var Files embed.FS

//go:embed favicon.svg
var favicon []byte

var FaviconURL = template.URL("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(favicon))

var templates = sync.OnceValue(func() *template.Template {
	return template.Must(template.ParseFS(Files, "*.html", "*.css", "*.js"))
})

func Templates() *template.Template { return template.Must(templates().Clone()) }
