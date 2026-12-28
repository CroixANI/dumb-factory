package prompts

type ImplementationPath struct {
	Status string
	Name   string
}

type ImplementationRetry struct {
	Branch, StartSHA, HeadSHA, AheadOf string
	Ahead                              int
	Paths                              []ImplementationPath
	Overflow, ProtectedOmitted         bool
}

func (retry ImplementationRetry) Render() string { return render("resume-implementation", retry) }
