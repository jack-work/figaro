package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"go.opentelemetry.io/otel/attribute"
)

type CatchUpConfig struct {
	Context     context.Context
	Log         arialog.Log[message.Message]
	Translator  arialog.Log[[]json.RawMessage]
	Form        Form
	Studies     map[string]Form
	Fingerprint string
	Provider    string
	Channel     string
	Encode      func(message.Message, form.Snapshot) ([]json.RawMessage, error)
	BatchBytes  int

	ReportEncodeError func(uint64, error)
	ReportWriteError  func(uint64, error)
	ReportStopped     func(beforeLT uint64, rowsWritten int)
	Phase             func(name string)
}

func TracePhases(ctx context.Context) func(string) {
	return func(name string) { figOtel.Event(ctx, "provider.catchup."+name) }
}

const defaultCatchUpBatchBytes = 8 << 20

func (cfg CatchUpConfig) batchBytes() int {
	if cfg.BatchBytes > 0 {
		return cfg.BatchBytes
	}
	return defaultCatchUpBatchBytes
}

func (cfg CatchUpConfig) cancelled() error {
	if cfg.Context == nil {
		return nil
	}
	return cfg.Context.Err()
}

func LogCatchUpStopped(provider string) func(beforeLT uint64, rowsWritten int) {
	return func(beforeLT uint64, rowsWritten int) {
		slog.Info("catch-up stopped: the turn was cancelled",
			"provider", provider, "before_lt", beforeLT, "rows_written", rowsWritten)
	}
}

func (cfg CatchUpConfig) phase(name string) {
	if cfg.Phase != nil {
		cfg.Phase(name)
	}
}

type CatchUpStats struct {
	Entries    int
	Visited    int
	Encoded    int
	Unwritten  int
	RepairedAt uint64
	FromAside  int
}

var ErrNoTranslator = errors.New("provider: no translator log")

func CatchUp(cfg CatchUpConfig) (stats CatchUpStats, err error) {
	defer func(start time.Time) {
		figOtel.RecordCatchUp(context.Background(), time.Since(start), stats.Visited, stats.Encoded,
			attribute.String("provider", cfg.Provider))
	}(time.Now())
	if cfg.Translator == nil {
		return stats, ErrNoTranslator
	}
	if arialog.ViewHidesOwnRows(cfg.Log) {
		return stats, arialog.ErrViewHidesOwnRows
	}
	if arialog.ViewHidesOwnRows(cfg.Translator) {
		slog.Warn("translator view serves an ancestor where this node owns rows; re-deriving from the fig IR",
			"provider", cfg.Provider, "rows", cfg.Translator.Len())
		if err := cfg.Translator.Clear(); err != nil {
			return stats, fmt.Errorf("clear a view that hides own rows: %w", err)
		}
	}

	seen, err := judgeRows(cfg)
	if err != nil {
		return stats, err
	}
	watermark, entries, total := seen.watermark, seen.entries, seen.total
	var aside map[asideKey][]json.RawMessage
	if seen.wrong != rowsWhole {
		cfg.phase("repairing")
		if watermark, stats.RepairedAt, err = repairRows(cfg, seen.wrong, watermark); err != nil {
			return stats, err
		}
		if stats.RepairedAt == 0 {
			if seen.unread == 0 {
				cfg.memory().brake(cfg.channel(), seen.off)
			}
			slog.Warn("fewer translator rows than records, and every record that reads has its row; nothing is cleared",
				"provider", cfg.Provider, "rows", seen.have, "off", seen.off, "watermark", watermark)
		} else {
			level, what := slog.LevelWarn, "translator rows are not sent as they are; re-deriving from the fig IR"
			if aside = asideRows(cfg); len(aside) > 0 {
				level, what = slog.LevelDebug, "the rows of an idle figaro were dropped; making them again"
			} else if watermark != 0 && cfg.Translator.Len() == seen.have-1 {
				level, what = slog.LevelDebug, "the newest row stood over records that had none yet; deriving them"
			}
			slog.Log(context.Background(), level, what,
				"provider", cfg.Provider, "why", string(seen.wrong), "rows", seen.have,
				"figaro_lt", stats.RepairedAt, "watermark", seen.watermark)
			entries, total = arialog.TailAfter(cfg.Log, watermark)
		}
	}
	tail, held := cfg.Translator.PeekTail()
	if held && tail.FigaroLT > watermark {
		slog.Warn("translator rows lie above the catch-up watermark; re-deriving from the fig IR",
			"provider", cfg.Provider, "watermark", watermark, "tail_figaro_lt", tail.FigaroLT)
		if err := cfg.Translator.Clear(); err != nil {
			return stats, fmt.Errorf("clear rows above the watermark %d: %w", watermark, err)
		}
		if left, ok := cfg.Translator.PeekTail(); ok {
			return stats, fmt.Errorf("clear left rows up to figaro lt %d in place; refusing to re-derive below them", left.FigaroLT)
		}
		held, watermark, aside = false, 0, nil
		entries, total = arialog.TailAfter(cfg.Log, watermark)
	}
	if aside == nil && len(entries) > 0 {
		aside = asideRows(cfg)
	}
	if a := attemptOf(cfg.Context); a != nil && !held && len(aside) == 0 {
		a.cleared = true
	}
	cfg.phase("verified")
	stats.Entries = total
	stats.Visited = len(entries)
	if stats.RepairedAt != 0 && watermark == 0 {
		defer func() {
			if err == nil {
				brakeIfStillOff(cfg)
			}
		}()
	}
	if len(entries) == 0 {
		return stats, nil
	}

	d := NewDeriver(cfg.Form, cfg.Studies)
	d.SeedAt(cfg.Log, cfg.Translator)
	cfg.phase("seeded")

	var (
		batch         []arialog.Entry[[]json.RawMessage]
		queued        int
		written       int
		stoppedBefore uint64
	)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		rows := batch
		batch, queued = nil, 0
		if _, werr := arialog.AppendBatch(cfg.Translator, rows); werr != nil {
			if cfg.ReportWriteError != nil {
				cfg.ReportWriteError(rows[0].FigaroLT, werr)
			}
			return fmt.Errorf("write rows from %d: %w", rows[0].FigaroLT, werr)
		}
		written += len(rows)
		for _, row := range rows {
			if len(row.Payload) > 0 {
				stats.Encoded++
			}
		}
		return nil
	}

	var failed error
	for _, entry := range entries {
		if err := cfg.cancelled(); err != nil {
			failed = fmt.Errorf("stopped before %d: %w", entry.LT, err)
			stoppedBefore = entry.LT
			break
		}
		encoded, translatable, err := d.Row(entry, cfg.Encode)
		if !translatable {
			continue
		}
		if err != nil {
			if cfg.ReportEncodeError != nil {
				cfg.ReportEncodeError(entry.LT, err)
			}
			failed = fmt.Errorf("encode at %d: %w", entry.LT, err)
			break
		}
		hash, herr := arialog.FigaroHash(entry.Payload)
		if herr != nil {
			failed = fmt.Errorf("hash record at %d: %w", entry.LT, herr)
			break
		}
		if kept, ok := aside[asideKey{entry.LT, hash}]; ok {
			encoded = kept
			stats.FromAside++
		}
		if len(encoded) == 0 {
			stats.Unwritten++
		}
		batch = append(batch, arialog.Entry[[]json.RawMessage]{
			FigaroLT:    entry.LT,
			Payload:     encoded,
			Fingerprint: cfg.Fingerprint,
			FigaroHash:  hash,
		})
		for _, raw := range encoded {
			queued += len(raw)
		}
		if queued >= cfg.batchBytes() {
			if failed = flush(); failed != nil {
				break
			}
		}
	}
	if werr := flush(); failed == nil {
		failed = werr
	}
	if stoppedBefore != 0 {
		cfg.phase("stopped")
		if cfg.ReportStopped != nil {
			cfg.ReportStopped(stoppedBefore, written)
		}
	}
	return stats, failed
}

func repairRows(cfg CatchUpConfig, wrong rowsWrong, watermark uint64) (trusted, repairedAt uint64, err error) {
	if wrong == rowsShort {
		if gap, cut, found := firstGap(cfg, watermark); found {
			switch err := cfg.Translator.TruncateFrom(cut); {
			case err == nil:
				return gap - 1, gap, nil
			case !errors.Is(err, arialog.ErrBelowForkBase):
				return 0, 0, fmt.Errorf("cut rows with a hole at %d: %w", gap, err)
			}
			repairedAt = gap
		} else {
			return watermark, 0, nil
		}
	}
	if err := cfg.Translator.Clear(); err != nil {
		return 0, 0, fmt.Errorf("clear damaged rows (%s): %w", wrong, err)
	}
	return 0, max(repairedAt, 1), nil
}

func SeedLT(rows arialog.Log[[]json.RawMessage]) uint64 {
	tail, ok := rows.PeekTail()
	if !ok {
		return 0
	}
	if len(tail.Payload) > 0 {
		return tail.FigaroLT
	}
	before := tail.LT
	for {
		page, _ := rows.ReadPage(0, before, 32)
		if len(page) == 0 {
			return 0
		}
		for i := len(page) - 1; i >= 0; i-- {
			if len(page[i].Payload) > 0 {
				return page[i].FigaroLT
			}
		}
		before = page[0].LT
	}
}

func genesisBelow(log arialog.Log[message.Message], watermark uint64) int {
	if watermark < 1 {
		return 0
	}
	if at, ok := log.Lookup(1); ok && at.Payload.Role == message.RoleGenesis {
		return 1
	}
	return 0
}

func firstGap(cfg CatchUpConfig, watermark uint64) (gap, cut uint64, found bool) {
	type rowKey struct{ lt, figaroLT uint64 }
	var rows []rowKey
	arialog.ScanAll(cfg.Translator, func(r arialog.Entry[[]json.RawMessage]) bool {
		rows = append(rows, rowKey{r.LT, r.FigaroLT})
		return true
	})
	i := 0
	arialog.ScanAll(cfg.Log, func(entry arialog.Entry[message.Message]) bool {
		if entry.LT > watermark {
			return false
		}
		if entry.Payload.Role == message.RoleGenesis {
			return true
		}
		for i < len(rows) && rows[i].figaroLT < entry.LT {
			i++
		}
		if i < len(rows) && rows[i].figaroLT == entry.LT {
			return true
		}
		gap, found = entry.LT, true
		if i < len(rows) {
			cut = rows[i].lt
		} else if len(rows) > 0 {
			cut = rows[len(rows)-1].lt + 1
		}
		return false
	})
	return gap, cut, found
}

func carriesBlocks(msg message.Message) bool { return msg.Role == message.RoleInput }

var ErrRowsUnchecked = errors.New("the translation rows did not open to check which model they are for; nothing was sent, and asking again is safe")

func ClearStaleTranslationCache(rows arialog.Log[[]json.RawMessage], fingerprint string) (string, bool, error) {
	held, err := arialog.ExtentOf(rows)
	if err != nil {
		return "", false, fmt.Errorf("read the fingerprint of the rows: %w", err)
	}
	if !held.TailReads || held.Tail.Fingerprint == "" || held.Tail.Fingerprint == fingerprint {
		return "", false, nil
	}
	return held.Tail.Fingerprint, true, rows.Clear()
}

func maxVersion(a, b uint64) uint64 {
	if b > a {
		return b
	}
	return a
}
