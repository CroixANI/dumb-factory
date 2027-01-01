package codexpeer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	contractFile = "contract.json"
	cliEnv       = "CODEX_APP_SERVER_CLI"
	updateEnv    = "CODEX_APP_SERVER_UPDATE"
)

type contractEntry struct {
	Step     int                 `json:"step"`
	Schema   string              `json:"schema"`
	Required map[string][]string `json:"required"`
}

func payload(frame []byte) (any, error) {
	value, err := decode(frame)
	if err != nil {
		return nil, err
	}
	fields, _ := value.(map[string]any)
	for _, key := range []string{"params", "result"} {
		if inner, ok := fields[key]; ok {
			return inner, nil
		}
	}
	return nil, fmt.Errorf("frame has no params or result")
}

func lookup(value any, pointer string) (any, bool) {
	for _, part := range strings.Split(pointer, "/")[1:] {
		switch node := value.(type) {
		case map[string]any:
			value = node[part]
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index >= len(node) {
				return nil, false
			}
			value = node[index]
		default:
			return nil, false
		}
	}
	return value, true
}

func TestFixtureSatisfiesContract(t *testing.T) {
	steps, err := Exchange(Version)
	if err != nil {
		t.Fatal(err)
	}
	data, err := fixtures.ReadFile("testdata/" + Version + "/" + contractFile)
	if err != nil {
		t.Fatal(err)
	}
	var contract []contractEntry
	if err := json.Unmarshal(data, &contract); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for i, step := range steps {
		if step.Schema == "" {
			continue
		}
		if checked >= len(contract) || contract[checked].Step != i+1 || contract[checked].Schema != step.Schema {
			t.Fatalf("step %d (%s) has no contract entry", i+1, step.Schema)
		}
		body, err := payload(step.Frame)
		if err != nil {
			t.Fatalf("step %d: %v", i+1, err)
		}
		for pointer, names := range contract[checked].Required {
			node, _ := lookup(body, pointer)
			fields, ok := node.(map[string]any)
			for _, name := range names {
				if _, present := fields[name]; !ok || !present {
					t.Errorf("step %d: %s%s lacks required %q", i+1, step.Schema, pointer, name)
				}
			}
		}
		checked++
	}
	if checked != len(contract) {
		t.Errorf("contract has %d entries, fixture has %d schema steps", len(contract), checked)
	}
}

func TestFixtureMatchesInstalledSchema(t *testing.T) {
	cli := os.Getenv(cliEnv)
	if cli == "" {
		t.Skipf("set %s to the Codex CLI %s to check the fixture against its generated schema", cliEnv, Version)
	}
	out, err := exec.Command(cli, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "codex-cli "+Version {
		t.Fatalf("%s --version = %q, %v; want codex-cli %s", cli, out, err, Version)
	}
	dir := t.TempDir()
	if out, err := exec.Command(cli, "app-server", "generate-json-schema", "--out", dir).CombinedOutput(); err != nil {
		t.Fatalf("generate-json-schema: %v: %s", err, out)
	}
	steps, err := Exchange(Version)
	if err != nil {
		t.Fatal(err)
	}
	unions := map[string]map[string]bool{}
	for _, name := range []string{"ClientRequest", "ClientNotification", "ServerRequest", "ServerNotification"} {
		unions[name] = methods(t, readSchema(t, dir, name))
	}
	contract := []contractEntry{}
	for i, step := range steps {
		checkMethod(t, i+1, step, unions)
		if step.Schema == "" {
			continue
		}
		body, err := payload(step.Frame)
		if err != nil {
			t.Fatalf("step %d: %v", i+1, err)
		}
		root := readSchema(t, dir, step.Schema)
		definitions, _ := root["definitions"].(map[string]any)
		required := map[string][]string{}
		if err := (walker{definitions: definitions}).collect(root, body, "", required); err != nil {
			t.Fatalf("step %d (%s): %v", i+1, step.Schema, err)
		}
		for _, names := range required {
			sort.Strings(names)
		}
		contract = append(contract, contractEntry{Step: i + 1, Schema: step.Schema, Required: required})
	}
	encoded, err := json.MarshalIndent(contract, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	path := filepath.Join("testdata", Version, contractFile)
	if os.Getenv(updateEnv) == "1" {
		if err := os.WriteFile(path, encoded, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, encoded) {
		t.Errorf("%s differs from the generated schema; rerun with %s=1 to rewrite it (%v)", path, updateEnv, err)
	}
}

func TestSchemaWalker(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal([]byte(`{"definitions":{"Item":{"oneOf":[
		{"properties":{"type":{"enum":["text"]},"text":{"type":"string"}},"required":["type","text"]},
		{"properties":{"type":{"enum":["tool"]},"tool":{"type":"string"}},"required":["type","tool"]}
	],"properties":{"startedAtMs":{"type":["integer","null"]}}}},
	"properties":{"item":{"$ref":"#/definitions/Item"},"count":{"type":"integer"}},"required":["item"]}`), &schema); err != nil {
		t.Fatal(err)
	}
	definitions, _ := schema["definitions"].(map[string]any)
	for value, want := range map[string]string{
		`{"item":{"type":"tool","tool":"submit","startedAtMs":1},"count":2}`: `{"":["item"],"/item":["tool","type"]}`,
		`{"item":{"type":"tool","text":"x"}}`:                                "no schema variant",
		`{"item":{"type":"text","text":"x"},"extra":1}`:                      `undeclared field "extra"`,
		`{"item":{"type":"text","text":"x","startedAtMs":"now"}}`:            "is not [integer null]",
		`{"count":1.5}`: `missing required "item"`,
	} {
		body, err := decode([]byte(value))
		if err != nil {
			t.Fatal(err)
		}
		required := map[string][]string{}
		err = (walker{definitions: definitions}).collect(schema, body, "", required)
		for _, names := range required {
			sort.Strings(names)
		}
		got, _ := json.Marshal(required)
		if err != nil {
			got = []byte(err.Error())
		}
		if !strings.Contains(string(got), want) {
			t.Errorf("%s: got %s, want %s", value, got, want)
		}
	}
}

func readSchema(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func methods(t *testing.T, union map[string]any) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	variants, _ := union["oneOf"].([]any)
	for _, variant := range variants {
		method, _ := lookup(variant, "/properties/method/enum/0")
		if name, ok := method.(string); ok {
			found[name] = true
		}
	}
	if len(found) == 0 {
		t.Fatal("the schema union declares no methods")
	}
	return found
}

func checkMethod(t *testing.T, number int, step Step, unions map[string]map[string]bool) {
	t.Helper()
	value, err := decode(step.Frame)
	if err != nil {
		t.Fatalf("step %d: %v", number, err)
	}
	fields, _ := value.(map[string]any)
	method, hasMethod := fields["method"].(string)
	if !hasMethod {
		return
	}
	union := "ServerNotification"
	if step.From == FromClient {
		union = "ClientNotification"
	}
	if _, hasID := fields["id"]; hasID {
		union = strings.TrimSuffix(union, "Notification") + "Request"
	}
	if !unions[union][method] {
		t.Errorf("step %d: %s does not declare %q", number, union, method)
	}
}

type walker struct {
	definitions map[string]any
	siblings    map[string]any
}

func (w walker) composed(schema map[string]any) walker {
	properties, _ := schema["properties"].(map[string]any)
	siblings := map[string]any{}
	for _, source := range []map[string]any{w.siblings, properties} {
		for key, value := range source {
			siblings[key] = value
		}
	}
	return walker{definitions: w.definitions, siblings: siblings}
}

func hasComposition(schema map[string]any) bool {
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		if _, ok := schema[key]; ok {
			return true
		}
	}
	return false
}

func (w walker) collect(node, value any, pointer string, required map[string][]string) error {
	if node == true {
		return nil
	}
	schema, ok := node.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: unsupported schema %v", pointer, node)
	}
	if ref, ok := schema["$ref"].(string); ok {
		definition, ok := w.definitions[strings.TrimPrefix(ref, "#/definitions/")]
		if !ok {
			return fmt.Errorf("%s: unknown reference %s", pointer, ref)
		}
		return w.collect(definition, value, pointer, required)
	}
	inner := w.composed(schema)
	parts, _ := schema["allOf"].([]any)
	for _, part := range parts {
		if err := inner.collect(part, value, pointer, required); err != nil {
			return err
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if variants, ok := schema[key].([]any); ok {
			if err := inner.variant(variants, value, pointer, required); err != nil {
				return err
			}
		}
	}
	if !typeMatches(schema["type"], value) {
		return fmt.Errorf("%s: %s is not %v", pointer, jsonType(value), schema["type"])
	}
	if options, ok := schema["enum"].([]any); ok && !enumContains(options, value) {
		return fmt.Errorf("%s: %v is not one of %v", pointer, value, options)
	}
	switch node := value.(type) {
	case map[string]any:
		return w.object(schema, node, pointer, required)
	case []any:
		if items, ok := schema["items"]; ok {
			for i, item := range node {
				if err := w.child().collect(items, item, pointer+"/"+strconv.Itoa(i), required); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (w walker) object(schema, node map[string]any, pointer string, required map[string][]string) error {
	names, _ := schema["required"].([]any)
	for _, name := range names {
		key, _ := name.(string)
		if _, ok := node[key]; !ok {
			return fmt.Errorf("%s: missing required %q", pointer, key)
		}
		if !containsString(required[pointer], key) {
			required[pointer] = append(required[pointer], key)
		}
	}
	properties, declared := schema["properties"].(map[string]any)
	declared = declared && !hasComposition(schema)
	for key, item := range node {
		sub, ok := properties[key]
		if !ok {
			sub, ok = schema["additionalProperties"]
		}
		if _, shared := w.siblings[key]; (!ok || sub == false) && shared {
			continue
		}
		if !ok || sub == false {
			if declared {
				return fmt.Errorf("%s: undeclared field %q", pointer, key)
			}
			continue
		}
		if err := w.child().collect(sub, item, pointer+"/"+key, required); err != nil {
			return err
		}
	}
	return nil
}

func (w walker) child() walker {
	return walker{definitions: w.definitions}
}

func (w walker) variant(variants []any, value any, pointer string, required map[string][]string) error {
	for _, variant := range variants {
		trial := map[string][]string{}
		if w.collect(variant, value, pointer, trial) == nil {
			for key, names := range trial {
				for _, name := range names {
					if !containsString(required[key], name) {
						required[key] = append(required[key], name)
					}
				}
			}
			return nil
		}
	}
	return fmt.Errorf("%s: no schema variant accepts the value", pointer)
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func enumContains(options []any, value any) bool {
	for _, option := range options {
		if reflect.DeepEqual(option, value) {
			return true
		}
	}
	return false
}

func typeMatches(declared, value any) bool {
	actual := jsonType(value)
	switch kind := declared.(type) {
	case nil:
		return true
	case string:
		return kind == actual || kind == "number" && actual == "integer"
	case []any:
		for _, item := range kind {
			if typeMatches(item, value) {
				return true
			}
		}
	}
	return false
}

func jsonType(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if _, err := v.Int64(); err == nil {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}
