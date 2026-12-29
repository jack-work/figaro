package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/sdk"
)

func formLogRequest(id, keys, since, n string) (rpc.FormLogRequest, error) {
	req := rpc.FormLogRequest{FigaroID: id}
	for _, k := range strings.Split(keys, ",") {
		if k = strings.TrimSpace(k); k != "" {
			req.Key = append(req.Key, k)
		}
	}
	if since != "" {
		if v, err := strconv.ParseUint(since, 10, 64); err == nil {
			req.After = v
		} else {
			req.Since = since
		}
	}
	if n != "" {
		limit, err := strconv.Atoi(n)
		if err != nil || limit <= 0 {
			return req, fmt.Errorf("form log -n %q: want a positive count", n)
		}
		req.Limit, req.Tail = limit, true
	}
	return req, nil
}

func runFormLog(loaded *config.Loaded, id, keys, since, n string, asJSON bool) {
	WithAngelus(loaded, func(acli *sdk.Angelus) error {
		ctx, cancel := commandContext()
		defer cancel()
		if id == "" {
			r, err := resolveBinding(ctx, acli, shellPID)
			if err != nil {
				return err
			}
			if !r.Found {
				die("form log: no figaro bound to this shell; name the form")
			}
			id = r.FigaroID
		}
		req, err := formLogRequest(id, keys, since, n)
		if err != nil {
			die("%s", err)
		}
		enc := json.NewEncoder(stdout)
		first := true
		for {
			resp, err := acli.FormLog(ctx, req)
			if err != nil {
				die("form log: %s", err)
			}
			if first && resp.Floor > 1 && req.After+1 < resp.Floor && !req.Tail {
				fmt.Fprintf(stderrw, "history of %s starts at v%d; older records were dropped by retention\n", id, resp.Floor)
			}
			first = false
			for _, r := range resp.Records {
				if asJSON {
					if err := enc.Encode(r); err != nil {
						return err
					}
					continue
				}
				for _, line := range formLogLines(r) {
					fmt.Fprintln(stdout, line)
				}
			}
			if !resp.More || req.Tail || len(resp.Records) == 0 {
				return nil
			}
			req.After = resp.Records[len(resp.Records)-1].Version
		}
	})
}

func formLogLines(r rpc.FormLogRecord) []string {
	at := "-"
	if t, err := time.Parse(time.RFC3339, r.At); err == nil {
		at = t.Local().Format("2006-01-02 15:04:05")
	}
	by := r.By.Principal
	if r.By.Aria != "" {
		by = shortID(r.By.Aria)
		for _, role := range r.By.Roles {
			if role.Name != "" {
				by += " " + role.Name
			}
		}
	}
	version := fmt.Sprintf("v%d", r.Version)
	if r.Merged > 1 {
		version = fmt.Sprintf("v%d..v%d", r.Version-r.Merged+1, r.Version)
	}
	var out []string
	for _, e := range form.Patch(r.Patch).Entries() {
		out = append(out, fmt.Sprintf("%s  %s  %s  %s  %s -> %s", version, at, by, e.Key, rawOrNone(e.Old), rawOrNone(e.New)))
	}
	return out
}

func rawOrNone(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "(none)"
	}
	return string(raw)
}

func shortID(id string) string {
	if len(id) > rpc.ShortIDLen {
		return id[:rpc.ShortIDLen]
	}
	return id
}
