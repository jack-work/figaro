package xwal

type NodeInfo struct {
	Trunk  string `json:"trunk,omitempty"`
	IsRoot bool   `json:"root,omitempty"`

	From string `json:"from,omitempty"`
	Kind string `json:"kind,omitempty"`
}

func stumpName(key string, n *NodeInfo) string {
	if n != nil && n.Kind == "loadout" {
		return key
	}
	return ""
}
