package main

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	earliestSecond = 946684800
	spanBits       = 59
)

type entry struct {
	kind     string
	sum      [sha256.Size]byte
	children map[string]*entry
}

func newDirectory() *entry {
	return &entry{kind: "directory", children: make(map[string]*entry)}
}

func contentTime(sum [sha256.Size]byte) time.Time {
	return time.Unix(earliestSecond, int64(binary.BigEndian.Uint64(sum[:8])>>(64-spanBits)))
}

func setTimes(root string, files []string) (int, error) {
	if len(files) == 0 {
		return 0, errors.New("no tracked files")
	}
	tree := newDirectory()
	for _, name := range files {
		file, err := readEntry(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			return 0, err
		}
		tree.add(strings.Split(name, "/"), file)
	}
	tree.sumDirectories()
	return tree.apply(root)
}

func readEntry(path string) (*entry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		return &entry{kind: "symlink", sum: sha256.Sum256([]byte(target))}, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is neither a regular file nor a symlink", path)
	}
	data, err := os.ReadFile(path)
	return &entry{kind: "file", sum: sha256.Sum256(data)}, err
}

func (e *entry) add(path []string, file *entry) {
	if len(path) == 1 {
		e.children[path[0]] = file
		return
	}
	next := e.children[path[0]]
	if next == nil {
		next = newDirectory()
		e.children[path[0]] = next
	}
	next.add(path[1:], file)
}

func (e *entry) sumDirectories() {
	if e.kind != "directory" {
		return
	}
	var lines []string
	for name, child := range e.children {
		child.sumDirectories()
		lines = append(lines, fmt.Sprintf("%q %s %x\n", name, child.kind, child.sum))
	}
	slices.Sort(lines)
	e.sum = sha256.Sum256([]byte(strings.Join(lines, "")))
}

func (e *entry) apply(path string) (int, error) {
	if e.kind == "symlink" {
		return 0, nil
	}
	count := 1
	for name, child := range e.children {
		applied, err := child.apply(filepath.Join(path, name))
		if err != nil {
			return 0, err
		}
		count += applied
	}
	modified := contentTime(e.sum)
	return count, os.Chtimes(path, modified, modified)
}
