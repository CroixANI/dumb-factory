package prompts

type ReviewPath struct {
	Status, Path, Destination string
}

type PinnedReview struct {
	Prompt, Base, MergeBase, Head string
	Commits                       int
	Changes                       []ReviewPath
	Incomplete                    bool
}

func (p PinnedReview) Render() string { return render("pinned-review", p) }

type AppServerReview struct {
	Assignment, MergeBase, Head string
}

func (r AppServerReview) Render() string { return render("app-server-review", r) }
