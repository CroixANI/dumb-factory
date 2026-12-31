package store

import (
	"encoding"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const reviewRecordSchemaFile = "testdata/review-record-schema.json"

func TestReviewRecordSchemaFields(t *testing.T) {
	data, err := os.ReadFile(filepath.FromSlash(reviewRecordSchemaFile))
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		SchemaVersion int      `json:"schema_version"`
		Fields        []string `json:"fields"`
	}
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("%s: %v", reviewRecordSchemaFile, err)
	}
	if want.SchemaVersion != ReviewRecordSchemaVersion {
		t.Errorf("%s has schema_version %d, ReviewRecordSchemaVersion is %d: update the file",
			reviewRecordSchemaFile, want.SchemaVersion, ReviewRecordSchemaVersion)
	}
	got := jsonFieldPaths(t, reflect.TypeOf(ReviewRecord{}), "")
	slices.Sort(got)
	slices.Sort(want.Fields)
	added, removed := missingFrom(got, want.Fields), missingFrom(want.Fields, got)
	if len(added) != 0 || len(removed) != 0 {
		t.Errorf("review record JSON fields differ from %s\nadded: %q\nremoved: %q\n"+
			"Binaries reject unknown fields and report such a record as corrupt, not as an unsupported version.\n"+
			"Raise ReviewRecordSchemaVersion, or confirm that older binaries will read new records "+
			"and that this binary still reads existing ones. Then update the file.", reviewRecordSchemaFile, added, removed)
	}
}

func missingFrom(names, other []string) []string {
	var out []string
	for _, name := range names {
		if !slices.Contains(other, name) {
			out = append(out, name)
		}
	}
	return out
}

func jsonFieldPaths(t *testing.T, typ reflect.Type, path string, active ...reflect.Type) []string {
	t.Helper()
	if slices.Contains(active, typ) {
		return nil
	}
	active = append(active, typ)
	if typ.Kind() == reflect.Pointer {
		return jsonFieldPaths(t, typ.Elem(), path, active...)
	}
	if typ == reflect.TypeOf((*time.Time)(nil)).Elem() {
		return nil
	}
	if hasCustomJSON(typ) {
		t.Fatalf("%q: %s has its own JSON encoding; teach this test its fields", path, typ)
	}
	switch typ.Kind() {
	case reflect.Slice, reflect.Array:
		return jsonFieldPaths(t, typ.Elem(), path+"[]", active...)
	case reflect.Map:
		return jsonFieldPaths(t, typ.Elem(), path+"{}", active...)
	case reflect.Interface:
		t.Fatalf("%q: the fields of %s are unknown; use a concrete type", path, typ)
	case reflect.Struct:
		return jsonStructPaths(t, typ, path, active)
	}
	return nil
}

func jsonStructPaths(t *testing.T, typ reflect.Type, path string, active []reflect.Type) []string {
	t.Helper()
	var out []string
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		embedded := field.Type
		if embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		promoted := field.Anonymous && name == "" && embedded.Kind() == reflect.Struct
		switch {
		case tag == "-" || !field.IsExported() && (!field.Anonymous || embedded.Kind() != reflect.Struct):
		case promoted:
			out = append(out, jsonFieldPaths(t, embedded, path, active...)...)
		default:
			if name == "" {
				name = field.Name
			}
			if path != "" {
				name = path + "." + name
			}
			out = append(out, name)
			out = append(out, jsonFieldPaths(t, field.Type, name, active...)...)
		}
	}
	slices.Sort(out)
	if len(slices.Compact(slices.Clone(out))) != len(out) {
		t.Fatalf("%q: %s repeats a JSON field name, which encoding/json resolves by depth and tags", path, typ)
	}
	return out
}

func hasCustomJSON(typ reflect.Type) bool {
	typ = reflect.PointerTo(typ)
	return typ.Implements(reflect.TypeOf((*json.Marshaler)(nil)).Elem()) ||
		typ.Implements(reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()) ||
		typ.Implements(reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()) ||
		typ.Implements(reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem())
}

type schemaWalkEmbedded struct {
	Promoted string `json:"promoted,omitempty"`
}

type schemaWalkItem struct {
	ID string `json:"id"`
}

type schemaWalkNode struct {
	*schemaWalkNode
	Parent   *schemaWalkNode  `json:"parent,omitempty"`
	Children []schemaWalkNode `json:"children"`
	Tree     schemaWalkTree   `json:"tree"`
	Left     schemaWalkItem   `json:"left"`
	Right    schemaWalkItem   `json:"right"`
}

type schemaWalkTree []schemaWalkTree

func TestJSONFieldPathsStopsAtRecursiveTypes(t *testing.T) {
	_ = schemaWalkNode{}.schemaWalkNode
	got := jsonFieldPaths(t, reflect.TypeOf(schemaWalkNode{}), "")
	want := []string{"children", "left", "left.id", "parent", "right", "right.id", "tree"}
	if !slices.Equal(got, want) {
		t.Errorf("paths = %q\nwant %q", got, want)
	}
}

func TestJSONFieldPaths(t *testing.T) {
	type sample struct {
		*schemaWalkEmbedded
		Pointer  *schemaWalkItem           `json:"pointer,omitempty"`
		Slice    []schemaWalkItem          `json:"slice"`
		Map      map[string]schemaWalkItem `json:"map"`
		At       *time.Time                `json:"at"`
		Untagged int
		Skipped  int `json:"-"`
		hidden   int
	}
	_ = sample{}.hidden
	got := jsonFieldPaths(t, reflect.TypeOf(sample{}), "")
	want := []string{"Untagged", "at", "map", "map{}.id", "pointer", "pointer.id", "promoted", "slice", "slice[].id"}
	if !slices.Equal(got, want) {
		t.Errorf("paths = %q\nwant %q", got, want)
	}
}
