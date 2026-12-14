package models

import (
	"encoding/json"
	"time"

	"github.com/jack-work/figaro/api/form"
)

const FormID = "@models"

const IRVersion = 3

const (
	SourceAPI     = "api"
	SourceMapping = "mapping"
	SourceConfig  = "config"
	SourceRefusal = "refusal"
)

const (
	ProviderKey     = "system.provider"
	ModelKey        = "system.model"
	OverrideKey     = "system.max_context_tokens"
	ContextTierKey  = "system.context_tier"
	LongContextTier = "long_context"
)

type Context struct {
	Default int `json:"default,omitempty"`
	Long    int `json:"long,omitempty"`
}

type RouteCandidate struct {
	Model         string   `json:"model"`
	APIs          []string `json:"apis"`
	ContextLength *int     `json:"context_length"`
}

type AutoRoute struct {
	Generation    string           `json:"generation"`
	Candidates    []RouteCandidate `json:"candidates"`
	ContextStatus string           `json:"context_status"`
}

func (a *AutoRoute) Capacity() int {
	if a == nil || a.ContextStatus != "known" || len(a.Candidates) == 0 {
		return 0
	}
	minimum := 0
	for _, c := range a.Candidates {
		if c.ContextLength == nil || *c.ContextLength <= 0 {
			return 0
		}
		if minimum == 0 || *c.ContextLength < minimum {
			minimum = *c.ContextLength
		}
	}
	return minimum
}

type PlanWindow struct {
	Window      string    `json:"window"`
	UsedPercent *float64  `json:"used_percent,omitempty"`
	ResetAt     time.Time `json:"reset_at,omitzero"`
	Status      string    `json:"status,omitempty"`
	Source      string    `json:"source,omitempty"`
	FetchedAt   time.Time `json:"fetched_at,omitzero"`
	Stale       bool      `json:"stale,omitempty"`
}

const (
	PlanAllowed        = "allowed"
	PlanAllowedWarning = "allowed_warning"
	PlanRejected       = "rejected"
)

type PlanUsage struct {
	Plan    string       `json:"plan,omitempty"`
	Windows []PlanWindow `json:"windows,omitempty"`
}

type Entry struct {
	ProviderMetadata json.RawMessage   `json:"provider_metadata,omitempty"`
	Discovery        *Discovery        `json:"rou2_discovery,omitempty"`
	Entitlement      *Entitlement      `json:"rou2_entitlement,omitempty"`
	Adapter          *Adapter          `json:"rou2_adapter,omitempty"`
	Auto             *AutoRoute        `json:"rou2_auto,omitempty"`
	PlanUsage        *PlanUsage        `json:"plan_usage,omitempty"`
	Name             string            `json:"name,omitempty"`
	Context          Context           `json:"context,omitzero"`
	MaxOutput        int               `json:"max_output,omitempty"`
	MaxPrompt        int               `json:"max_prompt,omitempty"`
	Images           *bool             `json:"images,omitempty"`
	ImageBytes       int               `json:"max_prompt_image_size,omitempty"`
	ImageCount       int               `json:"max_prompt_images,omitempty"`
	Tools            *bool             `json:"tools,omitempty"`
	Reasoning        *bool             `json:"reasoning,omitempty"`
	Efforts          []string          `json:"efforts,omitempty"`
	Hidden           bool              `json:"hidden,omitempty"`
	Endpoints        []string          `json:"endpoints,omitempty"`
	Src              map[string]string `json:"src,omitempty"`
}

func (e Entry) Window(tier string) int {
	if e.Auto != nil {
		return e.Auto.Capacity()
	}
	if tier == LongContextTier && e.Context.Long > 0 {
		return e.Context.Long
	}
	return e.Context.Default
}

func (e Entry) Limit(tier string) int {
	if e.Auto != nil {
		return e.Auto.Capacity()
	}
	win := e.Window(tier)
	if e.MaxPrompt > 0 && (win == 0 || e.MaxPrompt < win) {
		return e.MaxPrompt
	}
	return win
}

func (e Entry) TakesImages() (takes bool, src string) {
	if e.Images == nil {
		return false, ""
	}
	return *e.Images, e.Source("images")
}

func (e Entry) Source(field string) string { return e.Src[field] }

func (e *Entry) Mark(field, src string) {
	if e.Src == nil {
		e.Src = map[string]string{}
	}
	e.Src[field] = src
}

type Provider struct {
	Node
	Catalogs    []CatalogSource `json:"rou2_catalogs,omitempty"`
	IR          int             `json:"ir,omitempty"`
	CatalogOff  bool            `json:"catalog_off,omitempty"`
	RefreshedAt int64           `json:"refreshed_at,omitempty"`
	AttemptedAt int64           `json:"attempted_at,omitempty"`
	Error       string          `json:"error,omitempty"`
}

type Status struct {
	CatalogOff  bool
	RefreshedAt time.Time
	AttemptedAt time.Time
	Error       string
}

func Providers(catalog form.Snapshot) (map[string]Provider, error) {
	raw, err := json.Marshal(catalog)
	if err != nil {
		return nil, err
	}
	out := map[string]Provider{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	for name, p := range out {
		if p.IR != IRVersion {
			p.Node = Node{}
			out[name] = p
		}
	}
	return out, nil
}

func Current(catalog form.Snapshot, provider string) bool {
	n, ok := intAt(catalog, provider+".ir")
	return ok && n == IRVersion
}

func Lookup(catalog form.Snapshot, provider, model string) (Entry, bool) {
	var e Entry
	if provider == "" || model == "" || !Current(catalog, provider) {
		return e, false
	}
	raw, ok := catalog.Get(EntryKey(provider, model))
	if !ok || json.Unmarshal(raw, &e) != nil {
		return Entry{}, false
	}
	return e, true
}

func ProviderStatus(catalog form.Snapshot, provider string) (Status, bool) {
	if provider == "" {
		return Status{}, false
	}
	var st Status
	found := false
	if raw, ok := catalog.Get(provider + ".catalog_off"); ok {
		_ = json.Unmarshal(raw, &st.CatalogOff)
		if st.CatalogOff {
			found = true
		}
	}
	if ms, ok := intAt(catalog, provider+".refreshed_at"); ok {
		st.RefreshedAt, found = time.UnixMilli(int64(ms)), true
	}
	if ms, ok := intAt(catalog, provider+".attempted_at"); ok {
		st.AttemptedAt, found = time.UnixMilli(int64(ms)), true
	}
	if raw, ok := catalog.Get(provider + ".error"); ok {
		_ = json.Unmarshal(raw, &st.Error)
		found = true
	}
	return st, found
}

func Override(bound form.Snapshot) (int, bool) {
	n, ok := intAt(bound, OverrideKey)
	if !ok || n <= 0 {
		return 0, false
	}
	return n, true
}

func Subject(bound form.Snapshot) (provider, model string) {
	return stringAt(bound, ProviderKey), stringAt(bound, ModelKey)
}

func ContextLimit(catalog, bound form.Snapshot) int {
	provider, model := Subject(bound)
	if provider != "" && model != "" && Current(catalog, provider) {
		if raw, ok := catalog.Get(EntryKey(provider, model) + ".rou2_auto"); ok {
			var auto *AutoRoute
			if json.Unmarshal(raw, &auto) != nil {
				return 0
			}
			if auto != nil {
				capacity := auto.Capacity()
				if n, ok := Override(bound); ok && capacity > 0 && n < capacity {
					return n
				}
				return capacity
			}
		}
	}
	if n, ok := Override(bound); ok {
		return n
	}
	return EntryLimit(catalog, provider, model, stringAt(bound, ContextTierKey))
}

func EntryLimit(catalog form.Snapshot, provider, model, tier string) int {
	if provider == "" || model == "" || !Current(catalog, provider) {
		return 0
	}
	base := EntryKey(provider, model)
	if raw, ok := catalog.Get(base + ".rou2_auto"); ok {
		var auto *AutoRoute
		if json.Unmarshal(raw, &auto) != nil {
			return 0
		}
		if auto != nil {
			return auto.Capacity()
		}
	}
	var e Entry
	if raw, ok := catalog.Get(base + ".context"); ok {
		if json.Unmarshal(raw, &e.Context) != nil {
			return 0
		}
	}
	if maxPrompt, ok := intAt(catalog, base+".max_prompt"); ok && maxPrompt > 0 {
		e.MaxPrompt = maxPrompt
	}
	return e.Limit(tier)
}

func intAt(s form.Snapshot, key string) (int, bool) {
	raw, ok := s.Get(key)
	if !ok {
		return 0, false
	}
	var n int
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

func stringAt(s form.Snapshot, key string) string {
	raw, ok := s.Get(key)
	if !ok {
		return ""
	}
	var v string
	_ = json.Unmarshal(raw, &v)
	return v
}
