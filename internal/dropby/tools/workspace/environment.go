package workspace

type BuildArgs struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Setup       string `json:"setup"`
	Verify      string `json:"verify"`
	Update      bool   `json:"update"`
}
