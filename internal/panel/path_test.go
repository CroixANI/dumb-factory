package panel

import "testing"

func TestShortenHome(t *testing.T) {
	for name, tc := range map[string]struct{ path, home, want string }{
		"inside":                    {"/home/user/projects/r", "/home/user", "~/projects/r"},
		"home itself":               {"/home/user", "/home/user", "~"},
		"home with a slash":         {"/home/user/projects", "/home/user/", "~/projects"},
		"longer sibling":            {"/home/user2/projects", "/home/user", "/home/user2/projects"},
		"parent":                    {"/home", "/home/user", "/home"},
		"outside":                   {"/srv/home/user/r", "/home/user", "/srv/home/user/r"},
		"other case":                {"/home/User/r", "/home/user", "/home/User/r"},
		"backslash in a name":       {`/home/user\r`, "/home/user", `/home/user\r`},
		"macOS":                     {"/Users/me/Library/run.log", "/Users/me", "~/Library/run.log"},
		"macOS sibling":             {"/Users/me.old/run.log", "/Users/me", "/Users/me.old/run.log"},
		"Windows":                   {`C:\Users\Me\projects\r`, `C:\Users\Me`, `~\projects\r`},
		"Windows with Git slashes":  {"C:/Users/Me/projects/r", `C:\Users\Me`, "~/projects/r"},
		"Windows other case":        {`c:\users\me\r`, `C:\Users\Me`, `~\r`},
		"Windows sibling":           {`C:\Users\Me2\r`, `C:\Users\Me`, `C:\Users\Me2\r`},
		"Windows other drive":       {`D:\Users\Me\r`, `C:\Users\Me`, `D:\Users\Me\r`},
		"Windows network home":      {`\\server\users\me\r`, `\\server\users\me`, `~\r`},
		"Windows drive as the home": {`C:\work\r`, `C:\`, `C:\work\r`},
		"root as the home":          {"/work/r", "/", "/work/r"},
		"unknown home":              {"/work/r", "", "/work/r"},
		"relative home":             {"user/r", "user", "user/r"},
		"unknown path":              {"", "/home/user", ""},
	} {
		if got := ShortenHome(tc.path, tc.home); got != tc.want {
			t.Errorf("%s: ShortenHome(%q, %q) = %q, want %q", name, tc.path, tc.home, got, tc.want)
		}
	}
}
