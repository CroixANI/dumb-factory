package testcmd

import (
	"embed"
	"strconv"
	"strings"
	"text/template"
)

func ParseResponses(files embed.FS) func(string, map[string]any) string {
	base := template.New("responses").Option("missingkey=error").Funcs(template.FuncMap{"quote": strconv.Quote})
	templates := template.Must(base.ParseFS(files, "testdata/*.tmpl"))
	return func(name string, fields map[string]any) string {
		var out strings.Builder
		Must(templates.ExecuteTemplate(&out, name+".tmpl", fields))
		return out.String()
	}
}
