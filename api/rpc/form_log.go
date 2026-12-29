package rpc

type FormLogRequest struct {
	FigaroID string   `json:"figaro_id"`
	Key      []string `json:"key,omitempty"`
	After    uint64   `json:"after,omitempty"`
	Since    string   `json:"since,omitempty"`
	Until    uint64   `json:"until,omitempty"`
	Limit    int      `json:"limit,omitempty"`
	Tail     bool     `json:"tail,omitempty"`
}

type FormLogResponse struct {
	Head    uint64          `json:"head"`
	Floor   uint64          `json:"floor"`
	More    bool            `json:"more"`
	Records []FormLogRecord `json:"records"`
}

type FormLogRecord struct {
	Version uint64        `json:"version"`
	Merged  uint64        `json:"merged,omitempty"`
	At      string        `json:"at,omitempty"`
	By      FormLogWriter `json:"by"`
	Patch   FormPatch     `json:"patch"`
}

type FormLogWriter struct {
	Principal string        `json:"principal,omitempty"`
	Aria      string        `json:"aria,omitempty"`
	Roles     []FormLogRole `json:"roles,omitempty"`
	Client    string        `json:"client,omitempty"`
	Seq       uint64        `json:"seq,omitempty"`
}

type FormLogRole struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}
