package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReleaseListingPageOverlap(t *testing.T) {
	f := newRemote(t, "milestone", "1.2.3")
	f.existing(true, 5)
	emptyTag := ""
	untagged := release{ID: 7, Draft: true, Tag: &emptyTag}
	f.run = func(args ...string) ([]byte, error) {
		if args[2] == "--paginate" {
			return json.Marshal([][]release{{untagged}, f.list, f.list})
		}
		return f.command(args...)
	}
	f.check(t, false, "SHA256SUMS.txt", "publish")
	f.check(t, false)
}

func TestInvalidReleaseListings(t *testing.T) {
	const target = `{"id":42,"tag_name":"release/1.2.3","assets":[]}`
	for name, row := range map[string]string{
		"missing draft tag":   `{"id":7,"draft":true}`,
		"null draft tag":      `{"id":7,"draft":true,"tag_name":null}`,
		"empty published tag": `{"id":7,"draft":false,"tag_name":""}`,
		"missing ID":          `{"draft":true,"tag_name":""}`,
		"missing record":      `null`,
		"changed tag":         `{"id":42,"tag_name":"release/1.2.4","assets":[]}`,
		"changed title":       `{"id":42,"tag_name":"release/1.2.3","name":"another","assets":[]}`,
		"changed assets":      `{"id":42,"tag_name":"release/1.2.3","assets":[{"name":"new"}]}`,
		"different ID":        `{"id":43,"tag_name":"release/1.2.3","assets":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			p := publisher{tag: "release/1.2.3", run: func(...string) ([]byte, error) {
				return []byte("[[" + target + "],[" + row + "]]"), nil
			}}
			if r, err := p.findRelease(); err == nil || r != nil {
				t.Fatalf("findRelease() = %v, %v, want a listing error", r, err)
			}
		})
	}
}

func TestExactRemoteTag(t *testing.T) {
	const ref = "refs/tags/release/1.2.3"
	const suffix = "refs/tags/foo/" + ref
	const unrelated = other + "\t" + suffix + "\n" + other + "\t" + suffix + "^{}\n"
	const direct = verified + "\t" + ref + "\n"
	const annotated = other + "\t" + ref + "\n" + verified + "\t" + ref + "^{}\n"
	for _, tc := range []struct {
		name, output    string
		exists, wantErr bool
	}{
		{"suffix only", unrelated, false, false},
		{"lightweight", unrelated + direct, true, false},
		{"annotated", annotated + unrelated, true, false},
		{"different target", verified + "\t" + suffix + "\n" + other + "\t" + ref + "\n", false, true},
		{"peeled only", unrelated + verified + "\t" + ref + "^{}\n", false, true},
		{"duplicate target", direct + direct, false, true},
		{"duplicate peeled", annotated + verified + "\t" + ref + "^{}\n", false, true},
		{"missing tab", direct + "bad row\n", false, true},
		{"extra field", direct + other + "\t" + suffix + "\tmore\n", false, true},
		{"empty ref", other + "\t\n", false, true},
		{"empty component", other + "\trefs/tags//" + ref + "\n", false, true},
		{"invalid suffix ref", other + "\trefs/tags/bad.lock/" + ref + "\n", false, true},
		{"invalid peeled suffix", direct + other + "\t" + ref + "^wrong\n", false, true},
		{"invalid suffix hash", strings.Repeat("x", 40) + "\t" + suffix + "\n", false, true},
		{"invalid tag object", "abc\t" + ref + "\n" + verified + "\t" + ref + "^{}\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := publisher{tag: "release/1.2.3", sha: verified, run: func(...string) ([]byte, error) { return []byte(tc.output), nil }}
			exists, err := p.checkTag()
			if exists != tc.exists || (err != nil) != tc.wantErr {
				t.Fatalf("checkTag() = %t, %v, want exists %t, error %t", exists, err, tc.exists, tc.wantErr)
			}
		})
	}
}
