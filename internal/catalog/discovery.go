package catalog

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/jack-work/figaro/api/models"
)

func (r *Reader) FailedSources(body io.Reader) ([]models.CatalogSource, error) {
	root, err := catalogDocument(body)
	if err != nil {
		return nil, err
	}
	if at(root, []string{"object"}) != "list" || at(root, []string{"error", "type"}) != "rou2_error" || at(root, []string{"error", "code"}) != "subscription_catalog_unavailable" {
		return nil, fmt.Errorf("catalog: not a typed subscription failure")
	}
	raw := at(root, []string{"rou2_catalogs"})
	if raw == nil {
		return nil, fmt.Errorf("catalog: missing source statuses")
	}
	return readSources(raw)
}

func nativeID(id string) bool {
	if id == "" || len(id) > 256 || strings.TrimSpace(id) != id || strings.ContainsAny(id, "/\\?#") {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func oneOf(s string, values ...string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}

func project(raw any, into any) error {
	data, err := json.Marshal(raw)
	if err == nil {
		err = json.Unmarshal(data, into)
	}
	if err != nil {
		return fmt.Errorf("catalog: malformed discovery metadata")
	}
	return nil
}

func readSources(raw any) ([]models.CatalogSource, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("catalog: invalid source list")
	}
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("catalog: invalid source status")
		}
		for _, key := range []string{"upstream", "source", "scope", "fetched_at", "validated_at", "attempted_at", "stale", "complete", "error_code", "persistence"} {
			if _, present := obj[key]; !present {
				return nil, fmt.Errorf("catalog: incomplete source status")
			}
		}
		if _, ok := obj["stale"].(bool); !ok {
			return nil, fmt.Errorf("catalog: invalid source freshness")
		}
		if _, ok := obj["complete"].(bool); !ok {
			return nil, fmt.Errorf("catalog: invalid source completeness")
		}
	}
	var sources []models.CatalogSource
	if err := project(raw, &sources); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, s := range sources {
		if !nativeID(s.Upstream) || seen[s.Upstream] || !oneOf(s.Source, "chatgpt_native_models", "anthropic_oauth_models", "provider_models", "configured") || !oneOf(s.Scope, "account_reported", "provider_advertised", "unproven") || !oneOf(s.Persistence, "disk", "memory") {
			return nil, fmt.Errorf("catalog: invalid source status")
		}
		if s.ErrorCode != nil && !oneOf(*s.ErrorCode, "authentication_required", "permission_denied", "upstream_unavailable", "rate_limited", "invalid_response", "discovery_unavailable") {
			return nil, fmt.Errorf("catalog: invalid source error")
		}
		seen[s.Upstream] = true
	}
	return sources, nil
}

func quarantined(id string, sources []models.CatalogSource) bool {
	for _, s := range sources {
		if s.Quarantined() && (strings.HasPrefix(id, s.Upstream+"/") || len(sources) == 1) {
			return true
		}
	}
	return false
}

func readDiscovery(item any, e *models.Entry) error {
	if raw := at(item, []string{"provider_metadata"}); raw != nil {
		if _, ok := raw.(map[string]any); !ok {
			return fmt.Errorf("catalog: provider_metadata must be an object")
		}
		e.ProviderMetadata, _ = json.Marshal(raw)
	}
	if raw := at(item, []string{"rou2_discovery"}); raw != nil {
		var d models.Discovery
		if err := project(raw, &d); err != nil {
			return err
		}
		if !oneOf(d.State, "listed", "not_listed", "unknown", "seeded") || !oneOf(d.Source, "chatgpt_native_models", "anthropic_oauth_models", "provider_models", "configured") || !oneOf(d.Scope, "account_reported", "provider_advertised", "unproven") {
			return fmt.Errorf("catalog: invalid discovery status")
		}
		e.Discovery = &d
		e.Mark("rou2_discovery", models.SourceAPI)
	}
	if raw := at(item, []string{"rou2_entitlement"}); raw != nil {
		var ent models.Entitlement
		if err := project(raw, &ent); err != nil {
			return err
		}
		obj, ok := raw.(map[string]any)
		if !ok || len(obj) != 1 || ent.State != "unknown" {
			return fmt.Errorf("catalog: invalid entitlement status")
		}
		e.Entitlement = &ent
		e.Mark("rou2_entitlement", models.SourceAPI)
	}
	if raw := at(item, []string{"rou2_adapter"}); raw != nil {
		var a models.Adapter
		if err := project(raw, &a); err != nil {
			return err
		}
		if !oneOf(a.State, "supported", "unsupported", "unknown") || !oneOf(a.Protocol, "responses", "messages", "realtime", "unknown") {
			return fmt.Errorf("catalog: invalid adapter status")
		}
		for _, reason := range a.Reasons {
			if !oneOf(reason, "unsupported_protocol", "unsupported_operation", "unsupported_feature") {
				return fmt.Errorf("catalog: invalid adapter reason")
			}
		}
		e.Adapter = &a
		e.Mark("rou2_adapter", models.SourceAPI)
	}
	if e.ProviderMetadata != nil {
		e.Mark("provider_metadata", models.SourceAPI)
	}
	if e.Discovery != nil || e.Adapter != nil {
		e.Hidden = false
		delete(e.Src, "hidden")
	}
	return nil
}
