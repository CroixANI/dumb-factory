package factory

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(factoryGitHub)
	os.Exit(m.Run())
}

func factoryGitHub(c testcmd.Command) int {
	args := strings.Join(c.Args, " ")
	dispatch := c.Mode == "dispatch-gh"
	switch {
	case strings.HasPrefix(args, "api repos/o/r/issues?"):
		if dispatch {
			fmt.Println(`[{"number":107,"state":"open"},{"number":108,"state":"open"},{"number":109,"state":"open"},{"number":110,"state":"open"},{"number":111,"state":"open"}]`)
		} else {
			fmt.Println(`[{"number":3,"state":"open"},{"number":2,"state":"open"},{"number":1,"state":"open","body":"Blocked by #2"}]`)
		}
	case strings.Contains(args, "blockedBy"):
		fmt.Println(`{"data":{"repository":{"issue":{"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`)
	case strings.Contains(args, "timelineItems"):
		var number string
		for _, arg := range c.Args {
			if n, ok := strings.CutPrefix(arg, "number="); ok {
				number = n
			}
		}
		var state string
		switch {
		case dispatch && number == "108":
			state = `"state":"CLOSED","timelineItems":{"totalCount":0}`
		case dispatch && (number == "109" || number == "110" || number == "111"):
			state = `"state":"OPEN","timelineItems":{"totalCount":1}`
			if number == "109" && testcmd.Exists(c.File("merged")) {
				state = os.Getenv("AFTER")
			}
		case !dispatch && number == "2":
			state = `"state":"OPEN","timelineItems":{"totalCount":0}`
		case !dispatch && number == "3":
			state = `"state":"OPEN","timelineItems":{"totalCount":4}`
		default:
			return 1
		}
		fmt.Printf(`{"data":{"repository":{"issue":{"number":%s,%s}}}}`+"\n", number, state)
	default:
		return 1
	}
	return 0
}
