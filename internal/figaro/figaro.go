package figaro

import (
	"time"
)

type Figaro interface {
	ID() string
	Drain()
	Cut()
	Halt() bool
	Info() FigaroInfo
	Kill()
}

type FigaroInfo struct {
	ID               string    `json:"id"`
	State            string    `json:"state"`
	Provider         string    `json:"provider"`
	Model            string    `json:"model"`
	MessageCount     int       `json:"message_count"`
	TokensIn         int       `json:"tokens_in"`
	TokensOut        int       `json:"tokens_out"`
	CacheReadTokens  int       `json:"cache_read_tokens"`
	CacheWriteTokens int       `json:"cache_write_tokens"`
	ContextTokens    int       `json:"context_tokens"`
	ContextLimit     int       `json:"context_limit"`
	ContextExact     bool      `json:"context_exact"`
	CreatedAt        time.Time `json:"created_at"`
	LastActive       time.Time `json:"last_active"`
	AgentSince       time.Time `json:"agent_since"`
	WokeBy           string    `json:"woke_by,omitempty"`
	Mantra           string    `json:"mantra"`
	Cwd              string    `json:"cwd"`
	OutfitName       string    `json:"outfit_name"`
	OutfitVersion    string    `json:"outfit_version"`
	LastFigaroLT     uint64    `json:"last_figaro_lt"`
}
