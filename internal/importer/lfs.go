package importer

// LFSObject is a Git LFS file, by its SHA-256.
type LFSObject struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

// LFSLink is where to download a file, for a while, or why it can't be:
// an object of git-lfs's batch API, which GitHub and GitLab both serve.
type LFSLink struct {
	LFSObject
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Actions struct {
		Download *struct {
			Href   string            `json:"href"`
			Header map[string]string `json:"header"`
		} `json:"download"`
	} `json:"actions"`
}
