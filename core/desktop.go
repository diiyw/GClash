package core

type DesktopOptions struct {
	Columns   [4]string `json:"columns,omitzero"`
	Language  string    `json:"language,omitempty"`
	Accent    string    `json:"accent,omitempty"`
	Silent    bool      `json:"silent,omitempty"`
	TraySpeed bool      `json:"traySpeed,omitempty"`
}
