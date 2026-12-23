package provider

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type rowsWrong string

const (
	rowsWhole      rowsWrong = ""
	rowsMisaligned rowsWrong = "the last row is of another record"
	rowsUnjoined   rowsWrong = "the inherited rows do not meet the own rows"
	rowsShort      rowsWrong = "fewer rows than records"
	rowsSurplus    rowsWrong = "more rows than records"
	rowsUnread     rowsWrong = "a row that is counted did not read"
	rowsRefused    rowsWrong = "the provider refused their thinking"
)

type rowsLook struct {
	watermark uint64
	entries   []arialog.Entry[message.Message]
	total     int
	have      int
	off       int
	unread    int
	wrong     rowsWrong
}

func lookAtRows(cfg CatchUpConfig) (l rowsLook, err error) {
	rows, err := arialog.ExtentOf(cfg.Translator)
	if err != nil {
		return l, fmt.Errorf("read the translation rows: %w", err)
	}
	records, err := arialog.ExtentOf(cfg.Log)
	if err != nil {
		return l, fmt.Errorf("read the figaro's log: %w", err)
	}
	if rows.TailReads {
		l.watermark = rows.Tail.FigaroLT
	}
	cfg.phase("peeked")
	l.entries, l.total = arialog.TailAfter(cfg.Log, l.watermark)
	cfg.phase("tail_read")
	if l.total < records.Rows {
		return l, fmt.Errorf("read the figaro's log: %d of its %d records", l.total, records.Rows)
	}
	l.have = rows.Rows
	owed := l.total - len(l.entries) - genesisBelow(cfg.Log, l.watermark)
	l.off = l.have - owed
	if last := records.Tail.LT; records.TailReads {
		first := last - min(last, uint64(records.Rows))
		l.unread = int(last-min(last, max(l.watermark, first))) - len(l.entries)
	}
	switch off := l.off; {
	case rows.TailReads && misaligned(cfg.Log, rows.Tail):
		l.wrong = rowsMisaligned
	case !rows.Meets:
		l.wrong = rowsUnjoined
	case off == 0:
		spentRebuilds.forget(cfg)
	case spentRebuilds.on(cfg, off):
	case off < 0:
		l.wrong = rowsShort
	default:
		l.wrong = rowsSurplus
	}
	return l, nil
}

func misaligned(log arialog.Log[message.Message], tail arialog.Entry[[]json.RawMessage]) bool {
	if tail.FigaroHash == "" {
		return false
	}
	at, ok := log.Lookup(tail.FigaroLT)
	if !ok {
		return false
	}
	have, err := arialog.FigaroHash(at.Payload)
	return err == nil && have != tail.FigaroHash
}

func judgeRows(cfg CatchUpConfig) (rowsLook, error) {
	l, err := lookAtRows(cfg)
	if err != nil {
		return l, err
	}
	if asked := rebuildAsked(cfg); asked != rowsWhole {
		l.wrong = asked
		return l, nil
	}
	if l.wrong == rowsWhole {
		return l, nil
	}
	again, err := lookAtRows(cfg)
	if err == nil && again.wrong != rowsWhole && again.wrong != l.wrong {
		err = loseRow(cfg, again.watermark)
	}
	return again, err
}

func rebuildAsked(cfg CatchUpConfig) rowsWrong {
	if owed := owedRebuilds.of(cfg); owed != rowsWhole {
		return owed
	}
	if a := attemptOf(cfg.Context); a != nil && a.rebuild {
		return rowsUnread
	}
	return rowsWhole
}

type rebuildBrake struct{ off sync.Map }

var spentRebuilds rebuildBrake

type rowsKey struct{ aria, channel string }

func rowsKeyOf(cfg CatchUpConfig) (rowsKey, bool) {
	a := attemptOf(cfg.Context)
	if a == nil {
		return rowsKey{}, false
	}
	return rowsKey{a.aria, cfg.channel()}, true
}

type rebuildsOwed struct{ at sync.Map }

var owedRebuilds rebuildsOwed

func (p *rebuildsOwed) remember(aria, channel string, why rowsWrong) {
	p.at.Store(rowsKey{aria, channel}, why)
}

func (p *rebuildsOwed) of(cfg CatchUpConfig) rowsWrong {
	k, ok := rowsKeyOf(cfg)
	if !ok {
		return rowsWhole
	}
	why, _ := p.at.Load(k)
	owed, _ := why.(rowsWrong)
	return owed
}

func (p *rebuildsOwed) spend(cfg CatchUpConfig) {
	if k, ok := rowsKeyOf(cfg); ok {
		p.at.Delete(k)
	}
}

func (b *rebuildBrake) on(cfg CatchUpConfig, off int) bool {
	k, ok := rowsKeyOf(cfg)
	if !ok {
		return false
	}
	spent, held := b.off.Load(k)
	return held && spent == off
}

func (b *rebuildBrake) hold(cfg CatchUpConfig, l rowsLook) {
	if k, ok := rowsKeyOf(cfg); ok && l.unread == 0 {
		b.off.Store(k, l.off)
	}
}

func (b *rebuildBrake) forget(cfg CatchUpConfig) {
	if k, ok := rowsKeyOf(cfg); ok {
		b.off.Delete(k)
	}
}

func (b *rebuildBrake) spend(cfg CatchUpConfig) {
	k, ok := rowsKeyOf(cfg)
	if !ok {
		return
	}
	rows, err := arialog.ExtentOf(cfg.Translator)
	if err != nil || !rows.TailReads || !rows.Meets {
		return
	}
	owed := owedThrough(cfg.Log, rows.Tail.FigaroLT)
	if rows.Rows == owed {
		return
	}
	b.off.Store(k, rows.Rows-owed)
	slog.Error("translation rows are still off after a rebuild; they are sent as they are and not rebuilt again",
		"aria", k.aria, "channel", k.channel, "rows", rows.Rows, "records", owed)
}
