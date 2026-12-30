package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	verified = "1111111111111111111111111111111111111111"
	other    = "2222222222222222222222222222222222222222"
)

type remote struct {
	testing *testing.T
	publisher
	version      string
	tagCommit    string
	annotated    bool
	list         []release
	files        []asset
	writes       []string
	credentialed map[string]credentials
}

func newRemote(t *testing.T, event, version string) *remote {
	t.Helper()
	f := &remote{
		testing: t, version: version, tagCommit: verified,
		publisher: publisher{tag: "release/" + version, sha: verified, event: event, owner: "owner", dir: t.TempDir(), sleep: func(time.Duration) {}},
		list:      []release{},
	}
	f.run = f.command
	f.credentialed = make(map[string]credentials)
	f.runWithCredentials = func(c credentials, args ...string) ([]byte, error) {
		f.credentialed[strings.Join(args[:3], " ")] = c
		return f.run(args...)
	}
	var sums strings.Builder
	for _, platform := range []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64.exe"} {
		name := "dumb-factory-" + version + "-" + platform
		data := []byte(platform)
		if err := os.WriteFile(filepath.Join(f.dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
		f.files = append(f.files, uploaded(name, data))
	}
	f.files = append(f.files, uploaded("SHA256SUMS.txt", []byte(sums.String())))
	return f
}

func uploaded(name string, data []byte) asset {
	return asset{Name: name, State: "uploaded", Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(data)), Size: int64(len(data))}
}

func (f *remote) existing(draft bool, count int) {
	r := release{ID: 42, Tag: &f.tag, Name: f.version, Draft: draft, Prerelease: strings.Contains(f.version, "-"), Assets: append([]asset{}, f.files[:count]...)}
	r.Author.Login = "github-actions[bot]"
	f.list = []release{r}
}

func (f *remote) command(args ...string) ([]byte, error) {
	f.testing.Helper()
	ref := "refs/tags/" + f.tag
	cmd := strings.Join(args, " ")
	switch {
	case cmd == "git rev-parse HEAD":
		return []byte(verified + "\n"), nil
	case cmd == "git ls-remote --tags origin "+ref+" "+ref+"^{}":
		if f.tagCommit == "" {
			return nil, nil
		}
		if f.annotated {
			return []byte(other + "\t" + ref + "\n" + f.tagCommit + "\t" + ref + "^{}\n"), nil
		}
		return []byte(f.tagCommit + "\t" + ref + "\n"), nil
	case cmd == "gh api --paginate --slurp repos/{owner}/{repo}/releases?per_page=100":
		otherTag := f.tag + "0"
		return json.Marshal([][]release{{{ID: 1, Tag: &otherTag}}, f.list})
	case strings.HasPrefix(cmd, "git -c ") && strings.HasSuffix(cmd, " tag -a "+f.tag+" "+verified+" -m Release "+f.version):
		f.writes = append(f.writes, "tag")
	case cmd == "git push origin "+ref:
		f.writes = append(f.writes, "push")
		f.tagCommit, f.annotated = verified, true
	case cmd == "gh release create "+f.tag+" --verify-tag --draft --target "+verified+" --title "+f.version+" --generate-notes --prerelease="+fmt.Sprint(strings.Contains(f.version, "-")):
		f.writes = append(f.writes, "create")
		f.existing(true, 0)
		if f.tagToken != "" {
			f.list[0].Author.Login = f.owner
		}
	case cmd == "gh api repos/{owner}/{repo}/releases/assets/55":
		for _, a := range f.list[0].Assets {
			if a.ID == 55 {
				return json.Marshal(a)
			}
		}
		return nil, errors.New("unknown asset ID")
	case cmd == "gh api repos/{owner}/{repo}/releases/assets/55 -X DELETE":
		f.writes = append(f.writes, "delete starter")
		f.list[0].Assets = slices.DeleteFunc(f.list[0].Assets, func(a asset) bool { return a.ID == 55 })
	case slices.Contains(args, "--input"):
		path := args[len(args)-1]
		data, err := os.ReadFile(path)
		if err != nil {
			f.testing.Fatal(err)
		}
		a := uploaded(filepath.Base(path), data)
		endpoint := "https://uploads.github.com/repos/{owner}/{repo}/releases/42/assets?name=" + a.Name
		if !slices.Contains(f.files, a) || !slices.Equal(args, []string{"gh", "api", endpoint, "-X", "POST", "-H", "Content-Type: application/octet-stream", "--input", path}) {
			f.testing.Fatalf("unexpected upload %v", args)
		}
		f.writes = append(f.writes, a.Name)
		f.list[0].Assets = append(f.list[0].Assets, a)
	case cmd == "gh api repos/{owner}/{repo}/releases/42 -X PATCH -F draft=false":
		f.writes = append(f.writes, "publish")
		f.list[0].Draft = false
	default:
		f.testing.Fatalf("unexpected command %q", args)
	}
	return nil, nil
}

func (f *remote) check(t *testing.T, wantErr bool, writes ...string) {
	t.Helper()
	f.writes = nil
	err := f.publish()
	if (err != nil) != wantErr || !slices.Equal(f.writes, writes) {
		t.Fatalf("publish error = %v (want error %t), writes = %v, want %v", err, wantErr, f.writes, writes)
	}
}

func (f *remote) names() []string {
	var names []string
	for _, a := range f.files {
		names = append(names, a.Name)
	}
	return names
}

func TestMilestoneRecoveryAcrossFailures(t *testing.T) {
	f := newRemote(t, "milestone", "1.2.3")
	f.tagCommit = ""
	f.run = func(args ...string) ([]byte, error) {
		if args[2] == "create" {
			return nil, errors.New("release creation failed")
		}
		return f.command(args...)
	}
	f.check(t, true, "tag", "push")
	f.run = func(args ...string) ([]byte, error) {
		if slices.Contains(args, "--input") && len(f.list[0].Assets) == 2 {
			return nil, errors.New("interrupted upload")
		}
		return f.command(args...)
	}
	f.check(t, true, append([]string{"create"}, f.names()[:2]...)...)
	f.run = func(args ...string) ([]byte, error) {
		if slices.Contains(args, "PATCH") {
			return nil, errors.New("publish failed")
		}
		return f.command(args...)
	}
	f.check(t, true, f.names()[2:]...)
	f.run = f.command
	f.check(t, false, "publish")
	f.check(t, false)
}

func TestPublishFromExistingTag(t *testing.T) {
	for _, event := range []string{"milestone", "push"} {
		t.Run(event, func(t *testing.T) {
			f := newRemote(t, event, "1.2.3-rc.1")
			f.annotated = event == "milestone"
			f.check(t, false, append(append([]string{"create"}, f.names()...), "publish")...)
			f.check(t, false)
		})
	}
}

func TestResumePublishedRelease(t *testing.T) {
	f := newRemote(t, "milestone", "1.2.3")
	f.existing(false, 4)
	f.list[0].Assets = append(f.list[0].Assets, asset{Name: "other.txt"}, asset{ID: 55, Name: f.files[4].Name, State: "starter"})
	f.check(t, false, "delete starter", f.files[4].Name, "SHA256SUMS.txt")
	f.list[0].Assets[0].Digest = "older build"
	f.check(t, false)
}

func TestReleaseConflictsStopBeforeWrites(t *testing.T) {
	for name, setup := range map[string]func(*remote){
		"wrong checkout":        func(f *remote) { f.sha = other },
		"wrong lightweight tag": func(f *remote) { f.tagCommit = other },
		"wrong annotated tag":   func(f *remote) { f.annotated = true; f.tagCommit = other },
		"missing pushed tag":    func(f *remote) { f.event = "push"; f.list = []release{}; f.tagCommit = "" },
		"orphaned release":      func(f *remote) { f.tagCommit = "" },
		"ambiguous releases": func(f *remote) {
			second := f.list[0]
			second.ID++
			f.list = append(f.list, second)
		},
		"incompatible prerelease": func(f *remote) { f.list[0].Prerelease = true },
		"manual draft":            func(f *remote) { f.list[0].Author.Login = "person" },
		"wrong draft title":       func(f *remote) { f.list[0].Name = "another version" },
		"nonempty starter": func(f *remote) {
			f.list[0].Assets[0].ID = 55
			f.list[0].Assets[0].State = "starter"
		},
		"mismatched digest":    func(f *remote) { f.list[0].Assets[0].Digest = "other" },
		"mismatched manifest":  func(f *remote) { a := f.files[5]; a.Digest = "other"; f.list[0].Assets = append(f.list[0].Assets, a) },
		"unknown upload state": func(f *remote) { f.list[0].Assets[0].State = "unknown" },
		"empty local file": func(f *remote) {
			if err := os.Truncate(filepath.Join(f.dir, f.files[2].Name), 0); err != nil {
				f.testing.Fatal(err)
			}
		},
		"missing local file": func(f *remote) {
			if err := os.Remove(filepath.Join(f.dir, f.files[4].Name)); err != nil {
				f.testing.Fatal(err)
			}
		},
		"release lookup failed": func(f *remote) {
			f.run = func(args ...string) ([]byte, error) {
				if args[0] == "gh" {
					return nil, errors.New("API unavailable")
				}
				return f.command(args...)
			}
		},
		"tag lookup failed": func(f *remote) {
			f.run = func(args ...string) ([]byte, error) {
				if args[1] == "ls-remote" {
					return nil, errors.New("Git unavailable")
				}
				return f.command(args...)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRemote(t, "milestone", "1.2.3")
			f.existing(true, 1)
			setup(f)
			f.check(t, true)
		})
	}
}

func TestConcurrentTagAndReleaseCreation(t *testing.T) {
	for _, commit := range []string{verified, other, ""} {
		t.Run("remote_"+commit, func(t *testing.T) {
			f := newRemote(t, "milestone", "1.2.3")
			f.tagCommit = ""
			f.run = func(args ...string) ([]byte, error) {
				if args[1] == "push" {
					f.tagCommit = commit
					return nil, errors.New("concurrent tag creation")
				}
				if args[2] == "create" {
					f.existing(false, 6)
					return nil, errors.New("concurrent publication")
				}
				return f.command(args...)
			}
			f.check(t, commit != verified, "tag")
		})
	}
}

func TestRecheckBeforePublishingDraft(t *testing.T) {
	for name, change := range map[string]func(*remote){
		"tag changed":      func(f *remote) { f.tagCommit = other },
		"release replaced": func(f *remote) { f.list[0].ID++ },
		"upload missing":   func(f *remote) { f.list[0].Assets = f.files[:5] },
		"digest changed":   func(f *remote) { f.list[0].Assets[0].Digest = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRemote(t, "milestone", "1.2.3")
			f.existing(true, 5)
			f.run = func(args ...string) ([]byte, error) {
				out, err := f.command(args...)
				if slices.Contains(args, "--input") {
					change(f)
				}
				return out, err
			}
			f.check(t, true, "SHA256SUMS.txt")
		})
	}
}

func TestStarterThatFinishedUploadingIsPreserved(t *testing.T) {
	f := newRemote(t, "push", "1.2.3")
	f.existing(false, 5)
	f.list[0].Assets = append(f.list[0].Assets, asset{ID: 55, Name: f.files[5].Name, State: "starter"})
	f.run = func(args ...string) ([]byte, error) {
		if args[2] == "repos/{owner}/{repo}/releases/assets/55" {
			f.list[0].Assets[5] = f.files[5]
			f.list[0].Assets[5].ID = 55
		}
		return f.command(args...)
	}
	f.check(t, true)
	f.check(t, false)
}

func TestDraftReadback(t *testing.T) {
	for _, scenario := range []string{"delayed", "missing", "invalid", "moved tag", "lost response"} {
		t.Run(scenario, func(t *testing.T) {
			f := newRemote(t, "milestone", "1.2.3")
			var waits []time.Duration
			f.sleep = func(d time.Duration) { waits = append(waits, d) }
			reads := 0
			f.run = func(args ...string) ([]byte, error) {
				if args[2] == "--paginate" && len(f.list) > 0 {
					reads++
					if scenario == "invalid" {
						return []byte("invalid"), nil
					}
					if reads <= 2 || scenario == "missing" {
						return []byte("[[]]"), nil
					}
				}
				out, err := f.command(args...)
				if args[2] == "create" {
					if scenario == "lost response" {
						return nil, errors.New("connection lost")
					}
					if scenario == "moved tag" {
						f.tagCommit = other
					}
				}
				return out, err
			}
			expected := []time.Duration{time.Second, 2 * time.Second}
			switch scenario {
			case "delayed", "lost response":
				f.check(t, false, append(append([]string{"create"}, f.names()...), "publish")...)
			case "missing":
				expected = append(expected, 4*time.Second, 8*time.Second)
				f.check(t, true, "create")
			case "invalid":
				expected = nil
				f.check(t, true, "create")
			case "moved tag":
				f.check(t, true, "create")
			}
			if !slices.Equal(waits, expected) || reads < len(expected)+1 {
				t.Fatalf("reads=%d delays=%v want %v", reads, waits, expected)
			}
		})
	}
}
