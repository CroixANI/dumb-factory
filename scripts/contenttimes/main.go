package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
)

func main() {
	if len(os.Args) != 1 {
		log.Fatal("usage: go run ./scripts/contenttimes")
	}
	files, err := trackedFiles(".")
	if err != nil {
		log.Fatal(err)
	}
	count, err := setTimes(".", files)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("set %d content-derived modification times", count)
}

func trackedFiles(root string) ([]string, error) {
	cmd := exec.Command("git", "ls-files", "-z")
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), nil
}
