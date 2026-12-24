package angelus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/handle"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/jkrpc"
)

func (h *handlers) bind(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.BindRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	if err := h.requireAria(req.FigaroID); err != nil {
		return nil, fmt.Errorf("bind: %w", err)
	}
	done, err := h.angelus.enterLiving(req.FigaroID)
	if err != nil {
		return nil, fmt.Errorf("bind: %w", err)
	}
	defer done()
	if err := h.angelus.Registry.Bind(req.PID, req.FigaroID, req.AtMainLT); err != nil {
		return nil, err
	}
	h.navPush(req.PID, req.FigaroID)
	return rpc.BindResponse{OK: true}, nil
}

func (h *handlers) memberRef(ref string) (string, error) {
	if err := rpc.ValidateAriaRef(ref); err != nil {
		return "", err
	}
	node, id := rpc.SplitNode(ref)
	full, ok := h.peerNamed(node)
	if !ok || h.isSelf(full) {
		return "", fmt.Errorf("%s: node %s is not a member of this node's troupe", ref, node)
	}
	return full + rpc.NodeSeparator + id, nil
}

// requireAria proves an aria exists without constructing anything.
func (h *handlers) requireAria(id string) error {
	if node, _ := rpc.SplitNode(id); node != "" && !h.isSelf(node) {
		_, err := h.memberRef(id)
		return err
	}
	if err := rpc.ValidateAriaID(id); err != nil {
		return err
	}
	if h.catalog(id) != nil || isCallerFormID(id) || isNavFormID(id) {
		return nil
	}
	if h.angelus.Registry.Get(id) != nil {
		return nil
	}
	// Meta is not an existence check (nil,nil for unknown), and Open would decode the IR.
	if _, ok := h.angelus.Backend.NodeLink(id); !ok {
		return fmt.Errorf("aria %s not found", id)
	}
	return nil
}

func (h *handlers) attach(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.AttachRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	start := time.Now()
	defer func() {
		if took := time.Since(start); took >= slowReadAfter {
			slog.Info("slow attach", "aria", req.FigaroID, "ms", took.Milliseconds())
		}
	}()
	if err := h.requireAria(req.FigaroID); err != nil {
		return nil, fmt.Errorf("attach %s: %w", req.FigaroID, err)
	}
	may := h.mayOn(ctx, req.FigaroID)
	resp := rpc.AttachResponse{FigaroID: req.FigaroID, May: may}
	if slices.Contains(may, rpc.VerbRead) {
		resp.Role = h.roleHolder(req.FigaroID)
	}
	return resp, nil
}

func (h *handlers) sendingThroughRole(ctx context.Context, ref string, params json.RawMessage, next jkrpc.HandlerFunc) (any, error) {
	role := rpc.AriaOf(params)
	holder, err := h.holderOfSentRole(ctx, role)
	if err != nil || holder == role {
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rpc.MethodQua, err)
		}
		return next(ctx, params)
	}
	if params, err = rpc.WithAria(params, holder); err != nil {
		return nil, err
	}
	if !h.knownID(holder) {
		placed, node, _, err := h.placeParams(ctx, rpc.MethodQua, params)
		if err != nil {
			return nil, h.refusedAsRole(ctx, err, role, holder, ref)
		}
		if node != "" {
			res, err := h.forward(ctx, node, rpc.MethodQua, placed)
			return res, h.refusedAsRole(ctx, err, role, holder, ref)
		}
		params = placed
	}
	res, err := next(ctx, params)
	return res, h.refusedAsRole(ctx, err, role, holder, ref)
}

func (h *handlers) holderOfSentRole(ctx context.Context, id string) (string, error) {
	if !strings.HasPrefix(id, "@") || h.allowed(ctx, rpc.VerbSend, authz.Aria(id)) != nil {
		return id, nil
	}
	role := h.roleHolder(id)
	switch {
	case role == nil:
		return id, nil
	case role.Refused == "" && h.allowed(ctx, rpc.VerbSend, authz.Aria(role.Holder)) == nil:
		return role.Holder, nil
	case role.Refused != "" && h.allowed(ctx, rpc.VerbRead, authz.Aria(id)) == nil:
		return "", errors.New(role.Refused)
	}
	return "", fmt.Errorf("role %s reaches no aria a prompt can be sent to", id)
}

func (h *handlers) refusedAsRole(ctx context.Context, err error, role, holder, sent string) error {
	if err == nil || h.allowed(ctx, rpc.VerbRead, authz.Aria(role)) == nil {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, holder) && !strings.Contains(msg, handle.Words(holder, handle.MinWords)) &&
		!errors.Is(err, ErrReaped) && !errors.Is(err, ErrRetired) {
		return err
	}
	if h.allowed(ctx, rpc.VerbSend, authz.Aria(role)) != nil {
		return authz.NotFound(rpc.MethodQua, sent)
	}
	return fmt.Errorf("%s: role %s reaches no aria a prompt can be sent to", rpc.MethodQua, sent)
}

func (h *handlers) roleHolder(id string) *rpc.RoleHolder {
	if !strings.HasPrefix(id, "@") || h.angelus.Backend == nil {
		return nil
	}
	snap, err := h.angelus.Backend.FormState(id)
	if err != nil {
		return nil
	}
	target := snap.Lookup("target-aria")
	if target == nil || *target == "" {
		return nil
	}
	if strings.Contains(*target, "@") {
		return &rpc.RoleHolder{Refused: fmt.Sprintf("role %s: target-aria %q is a form, not an aria; roles do not chain", id, *target)}
	}
	if err := h.refuseRoleOutOfBox(snap); err != nil {
		return &rpc.RoleHolder{Refused: fmt.Sprintf("role %s: %v", id, err)}
	}
	return &rpc.RoleHolder{Holder: *target, Sandbox: h.heldBox(snap)}
}

func (h *handlers) mayOn(ctx context.Context, id string) []rpc.Verb {
	may := []rpc.Verb{}
	for _, v := range []rpc.Verb{rpc.VerbRead, rpc.VerbListen, rpc.VerbSend} {
		if h.allowed(ctx, v, authz.Aria(id)) == nil {
			may = append(may, v)
		}
	}
	return may
}

func (h *handlers) resolve(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.ResolveRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	// A dormant aria is a found aria; resolving must not wake it.
	id, _, lt := h.angelus.Registry.Resolve(req.PID)
	hist := h.nav.Get(req.PID)
	if id == "" {
		return rpc.ResolveResponse{Found: false, History: hist.IDs, Pos: hist.Pos}, nil
	}
	return rpc.ResolveResponse{FigaroID: id, Found: true, AtMainLT: lt, History: hist.IDs, Pos: hist.Pos}, nil
}

func (h *handlers) unbind(ctx context.Context, params json.RawMessage) (interface{}, error) {
	var req rpc.UnbindRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, err
	}
	h.angelus.Registry.Unbind(req.PID)
	return rpc.UnbindResponse{OK: true}, nil
}
