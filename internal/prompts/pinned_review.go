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
