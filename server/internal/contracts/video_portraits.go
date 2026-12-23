package contracts

type VideoPortrait struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Group   string `json:"group"`
	Preview string `json:"preview,omitempty"`
}
type VideoPortraitCatalog struct {
	UserID     string          `json:"userId"`
	TeamID     string          `json:"teamId"`
	Configured bool            `json:"configured"`
	Items      []VideoPortrait `json:"items"`
}
