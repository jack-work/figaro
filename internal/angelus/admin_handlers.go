package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/logring"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/upstream"
	"github.com/jack-work/figaro/internal/wirelog"
)

func (h *handlers) status(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.StatusRequest
	if len(params) > 0 {
		_ = json.Unmarshal(params, &req)
	}
	var mem *rpc.MemStatus
	if !req.SkipMem {
		mem = h.angelus.MemStatus()
	}
	return rpc.StatusResponse{
		Uptime:       h.angelus.StartedAt.UnixMilli(),
		FigaroCount:  h.angelus.Registry.FigaroCount(),
		BoundPIDs:    h.angelus.Registry.BoundPIDCount(),
		Build:        h.angelus.Build,
		Release:      h.angelus.Release,
		Protocol:     rpc.ProtocolVersion,
		Capabilities: daemonCapabilities,
		Node:         h.nodeID(),
		Cwd:          daemonDir(),
		Store:        storeFingerprint(),
		Mem:          mem,
	}, nil
}

func (h *handlers) memCollect(ctx context.Context, params json.RawMessage) (interface{}, error) {
	return rpc.StatusResponse{
		Uptime:       h.angelus.StartedAt.UnixMilli(),
		FigaroCount:  h.angelus.Registry.FigaroCount(),
		BoundPIDs:    h.angelus.Registry.BoundPIDCount(),
		Build:        h.angelus.Build,
		Release:      h.angelus.Release,
		Protocol:     rpc.ProtocolVersion,
		Capabilities: daemonCapabilities,
		Node:         h.nodeID(),
		Mem:          h.angelus.MemCollectStatus(),
	}, nil
}

func (h *handlers) pprofArm(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.PprofArmRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
	}
	path, err := h.angelus.ArmPprof(req.Arm)
	if err != nil {
		return nil, err
	}
	return rpc.PprofArmResponse{Socket: path}, nil
}

func (h *handlers) admission(context.Context, json.RawMessage) (interface{}, error) {
	return rpc.AdmissionResponse{Drift: h.angelus.fanoutDrift(), Over: h.angelus.fanoutOver(), Unmirrored: h.angelus.fanoutUnmirrored(), Switches: h.enforcementSwitches()}, nil
}

func (h *handlers) enforcementSwitches() []rpc.EnforcementSwitch {
	p := h.angelus.Policies
	if p == nil {
		return nil
	}
	var out []rpc.EnforcementSwitch
	for _, s := range authz.Switches() {
		out = append(out, rpc.EnforcementSwitch{Name: s.String(), On: p.Enforces(s), WouldRefuse: p.WouldRefused(s)})
	}
	return out
}

func (h *handlers) residents(context.Context, json.RawMessage) (interface{}, error) {
	return rpc.ResidentsResponse{Residents: h.angelus.Residents()}, nil
}

func (h *handlers) providerLedger(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.ProviderLedgerRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
	}

	out := []rpc.ProviderRound{}
	retained := 0
	if ring := figOtel.Recent(); ring != nil {
		entries := ring.Recent(0, func(e logring.Entry) bool { return e.Msg == wirelog.RoundLog })
		retained = len(entries)
		for _, e := range entries {
			r := roundFromLog(e)
			if req.Aria != "" && r.Aria != req.Aria {
				continue
			}
			out = append(out, r)
		}
	}

	for _, f := range wirelog.Outstanding() {
		if req.Aria != "" && f.Aria != req.Aria {
			continue
		}
		out = append(out, rpc.ProviderRound{
			Seq: f.Seq, Aria: f.Aria, Method: f.Method, URL: f.URL,
			StartedAtMS: f.StartedAt.UnixMilli(),
			DurationMS:  f.Age().Milliseconds(),
			ReqBytes:    f.ReqBytes,
			InFlight:    true,
			Stream:      streamFromWirelog(f.Stream),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAtMS < out[j].StartedAtMS })

	if req.Limit > 0 && len(out) > req.Limit {
		out = out[len(out)-req.Limit:]
	}
	conns := upstream.Shared().Stats()
	return rpc.ProviderLedgerResponse{Rounds: out, Retained: retained,
		Connections:  &rpc.ProviderConnections{Open: conns.Open, Dropped: conns.Dropped},
		DecideRoutes: h.breaker.Resting()}, nil
}

// roundFromLog reads what wirelog wrote; the attribute names are the whole contract.
func roundFromLog(e logring.Entry) rpc.ProviderRound {
	r := rpc.ProviderRound{
		Seq:         e.Seq,
		StartedAtMS: e.Time.UnixMilli(),
		Aria:        logAttrString(e, "aria"),
		Method:      logAttrString(e, "method"),
		URL:         logAttrString(e, "url"),
		RequestID:   logAttrString(e, "request_id"),
		Err:         logAttrString(e, "err"),
		Status:      int(logAttrInt(e, "status")),
		DurationMS:  logAttrInt(e, "duration_ms"),
		ReqBytes:    logAttrInt(e, "req_bytes"),
		RetryAfterS: logAttrInt(e, "retry_after_s"),
	}
	// The record is written when the round-trip finishes; callers sort by start.
	r.StartedAtMS -= r.DurationMS
	for k, v := range e.Attrs {
		name, ok := strings.CutPrefix(k, "ratelimit_")
		if !ok {
			continue
		}
		if r.RateLimit == nil {
			r.RateLimit = map[string]string{}
		}
		r.RateLimit[strings.ReplaceAll(name, "_", "-")], _ = v.(string)
	}
	r.Stream = streamFromLog(e)
	return r
}

// A record without a stream status is a plain HTTP round-trip and gets no stream block.
func streamFromLog(e logring.Entry) *rpc.StreamStats {
	status := logAttrString(e, "stream_status")
	if status == "" {
		return nil
	}
	s := &rpc.StreamStats{
		Status:            status,
		ErrClass:          logAttrString(e, "stream_err_class"),
		Events:            logAttrInt(e, "stream_events"),
		UnknownEvents:     logAttrInt(e, "stream_unknown_events"),
		RespBytes:         logAttrInt(e, "resp_bytes"),
		FirstEventMS:      logAttrInt(e, "stream_first_event_ms"),
		FirstToolMS:       logAttrInt(e, "stream_first_tool_ms"),
		FirstArgumentMS:   logAttrInt(e, "stream_first_argument_ms"),
		ArgumentDeltas:    logAttrInt(e, "stream_argument_deltas"),
		ArgumentBytes:     logAttrInt(e, "stream_argument_bytes"),
		ArgumentUnmatched: logAttrInt(e, "stream_argument_unmatched"),
		TypesDropped:      logAttrInt(e, "stream_types_dropped"),
	}
	for k := range e.Attrs {
		name, ok := strings.CutPrefix(k, wirelog.StreamEventTypeAttrPrefix)
		if !ok {
			continue
		}
		if s.EventTypes == nil {
			s.EventTypes = map[string]int64{}
		}
		s.EventTypes[name] = logAttrInt(e, k)
	}
	return s
}

func streamFromWirelog(s *wirelog.StreamStats) *rpc.StreamStats {
	if s == nil {
		return nil
	}
	out := &rpc.StreamStats{
		Status:            s.Status,
		ErrClass:          s.ErrClass,
		Events:            s.Events,
		UnknownEvents:     s.UnknownEvents,
		RespBytes:         s.RespBytes,
		FirstEventMS:      s.FirstEventMS,
		FirstToolMS:       s.FirstToolMS,
		FirstArgumentMS:   s.FirstArgumentMS,
		ArgumentDeltas:    s.ArgumentDeltas,
		ArgumentBytes:     s.ArgumentBytes,
		ArgumentUnmatched: s.ArgumentUnmatched,
		TypesDropped:      s.TypesDropped,
	}
	if len(s.EventTypes) > 0 {
		out.EventTypes = make(map[string]int64, len(s.EventTypes))
		for k, v := range s.EventTypes {
			out.EventTypes[k] = v
		}
	}
	return out
}

func logAttrString(e logring.Entry, key string) string {
	s, _ := e.Attrs[key].(string)
	return s
}

func logAttrInt(e logring.Entry, key string) int64 {
	switch v := e.Attrs[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case uint64:
		return int64(v)
	case float64:
		return int64(v)
	}
	return 0
}

func (h *handlers) haltAndStop(ctx context.Context, params json.RawMessage) (interface{}, error) {
	stop := h.angelus.StopSelf
	if stop == nil {
		return nil, fmt.Errorf("this angelus cannot stop itself; nothing was hung up")
	}
	n := h.angelus.HaltTurns(5 * time.Second)
	slog.Info("halted every turn; stopping", "turns", n)
	time.AfterFunc(haltReplyGrace, stop)
	return rpc.HaltAndStopResponse{Halted: n}, nil
}

const haltReplyGrace = 200 * time.Millisecond

func (h *handlers) saveBindings(ctx context.Context, params json.RawMessage) (interface{}, error) {
	path := h.angelus.BindingsPath()
	if err := SaveBindings(h.angelus.Registry, path); err != nil {
		return nil, err
	}
	slog.Info("saved pid bindings", "path", path, "count", h.angelus.Registry.BoundPIDCount())
	return rpc.SaveBindingsResponse{
		OK:    true,
		Count: h.angelus.Registry.BoundPIDCount(),
	}, nil
}

func daemonDir() string {
	dir, _ := os.Getwd()
	return dir
}

func storeFingerprint() *rpc.StoreFingerprint {
	fp := store.Fingerprint()
	return &fp
}
