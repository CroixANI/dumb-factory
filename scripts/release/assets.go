package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type asset struct {
	ID                  int64
	Name, State, Digest string
	Size                int64
}

func buildAssets(dir, version string) ([]asset, error) {
	var files []asset
	var sums strings.Builder
	for _, platform := range []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64.exe"} {
		name := "dumb-factory-" + version + "-" + platform
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("empty binary %s", name)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		fmt.Fprintf(&sums, "%s  %s\n", digest, name)
		files = append(files, asset{Name: name, Size: int64(len(data)), Digest: "sha256:" + digest})
	}
	data := []byte(sums.String())
	const name = "SHA256SUMS.txt"
	if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
		return nil, err
	}
	return append(files, asset{Name: name, Size: int64(len(data)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}), nil
}

func (r release) complete(files []asset) bool {
	for _, file := range files {
		if !slices.ContainsFunc(r.Assets, func(a asset) bool {
			return a.Name == file.Name && a.State == "uploaded" && a.Size > 0
		}) {
			return false
		}
	}
	return true
}

func (r release) pending(files []asset) ([]asset, error) {
	byName := make(map[string]asset)
	for _, a := range r.Assets {
		if _, ok := byName[a.Name]; ok {
			return nil, fmt.Errorf("duplicate asset %s", a.Name)
		}
		byName[a.Name] = a
	}
	var pending []asset
	for _, file := range files {
		existing := byName[file.Name]
		switch {
		case existing.Name == "":
			pending = append(pending, file)
		case existing.State == "starter" && existing.Size == 0 && existing.ID > 0:
			pending = append(pending, existing)
		case existing.State != "uploaded" || existing.Size != file.Size || existing.Digest != file.Digest:
			return nil, fmt.Errorf("existing %s does not match the verified build", file.Name)
		}
	}
	return pending, nil
}

func (p publisher) upload(r *release, files []asset) error {
	pending, err := r.pending(files)
	if err != nil || len(pending) == 0 {
		return err
	}
	if err := p.requireTag(); err != nil {
		return err
	}
	for _, a := range pending {
		if a.State == "starter" {
			if err := p.removeStarter(a); err != nil {
				return err
			}
		}
		endpoint := fmt.Sprintf("https://uploads.github.com/%s/%d/assets?name=%s", releases, r.ID, a.Name)
		if _, err := p.run("gh", "api", endpoint, "-X", "POST", "-H", "Content-Type: application/octet-stream", "--input", filepath.Join(p.dir, a.Name)); err != nil {
			return err
		}
	}
	return nil
}

func (p publisher) removeStarter(a asset) error {
	path := fmt.Sprintf("%s/assets/%d", releases, a.ID)
	out, err := p.run("gh", "api", path)
	if err != nil {
		return err
	}
	var current asset
	if err := json.Unmarshal(out, &current); err != nil {
		return err
	}
	if current != a {
		return fmt.Errorf("upload state changed for %s", a.Name)
	}
	_, err = p.run("gh", "api", path, "-X", "DELETE")
	return err
}

func (p publisher) confirm(id int64, files []asset) (*release, error) {
	r, err := p.findRelease()
	if err != nil {
		return nil, err
	}
	if r == nil || r.ID != id || !r.complete(files) {
		return nil, fmt.Errorf("release %s disappeared, changed identity or is incomplete", p.tag)
	}
	if _, err := r.pending(files); err != nil {
		return nil, err
	}
	return r, p.requireTag()
}
