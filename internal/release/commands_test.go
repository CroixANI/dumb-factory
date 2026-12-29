package release

import (
	"embed"
	"fmt"
	"os"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
)

//go:embed testdata/*.tmpl
var responseFiles embed.FS

var renderResponse = testcmd.ParseResponses(responseFiles)

func TestMain(m *testing.M) {
	testcmd.Dispatch(archiveGitHub)
	os.Exit(m.Run())
}

func archiveGitHub(c testcmd.Command) int {
	switch c.Mode {
	case "publications":
		return publicationGitHub(c)
	case "archive-e2e-gh":
		return archiveEndToEndGitHub(c)
	case "archive-e2e-ssh":
		return archiveEndToEndTransport(c)
	case "archive-e2e-coder":
		return archiveEndToEndCoder(c)
	}
	if c.Mode == "archive-response" {
		fmt.Println(os.Getenv("ARCHIVE_PR_TEST_RESPONSE"))
		return 0
	}
	args := strings.Join(c.Args, " ")
	testcmd.Append(os.Getenv("ARCHIVE_CALLS"), args+"\n")
	switch {
	case strings.HasPrefix(args, "api repos/o/r/milestones?state=open&"):
		fmt.Printf("[%s]\n", os.Getenv("ARCHIVE_MILESTONE"))
	case args == "api repos/o/r/milestones/2":
		fmt.Println(os.Getenv("ARCHIVE_MILESTONE"))
	case args == "api repos/o/r/milestones/2 -X PATCH -f state=closed":
		return 0
	case strings.HasPrefix(args, "api repos/o/r/pulls?state=open&"):
		fmt.Println(os.Getenv("ARCHIVE_PULLS"))
	case strings.HasPrefix(args, "api repos/o/r/issues?state=all&milestone=2&"):
		fmt.Println(os.Getenv("ARCHIVE_ISSUES"))
	case c.Arg(0) == "pr" && c.Arg(1) == "view":
		fmt.Println(os.Getenv("ARCHIVE_SNAPSHOT"))
	default:
		return 1
	}
	return 0
}
