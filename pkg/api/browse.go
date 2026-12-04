package api

type BrowseEntry struct {
	Name      string `json:"name"`
	Directory bool   `json:"directory"`
	Size      int64  `json:"size"`
}

type BrowseResult struct {
	Entries []BrowseEntry `json:"entries"`
	Next    int           `json:"next,omitempty"`
	Text    string        `json:"text"`
	Error   *Error        `json:"error,omitempty"`
}
