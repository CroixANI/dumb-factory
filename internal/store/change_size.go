package store

type LineCounts struct {
	Added   uint64 `json:"added"`
	Deleted uint64 `json:"deleted"`
}

type ChangeSize struct {
	BaseSHA       string      `json:"base_sha"`
	HeadSHA       string      `json:"head_sha"`
	Code          LineCounts  `json:"code"`
	Tests         LineCounts  `json:"tests"`
	TestData      *LineCounts `json:"test_data,omitempty"`
	Documentation LineCounts  `json:"documentation"`
	Other         LineCounts  `json:"other"`
}
