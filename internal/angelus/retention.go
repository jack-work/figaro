package angelus

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/formdelta"
	figOtel "github.com/jack-work/figaro/internal/otel"
	"github.com/jack-work/figaro/internal/store"
)

type formRetainer interface {
	RetainFormsCounted(ctx context.Context, dryRun bool, pace time.Duration) ([]store.FormRetention, int, error)
}

type formMerger interface {
	MergeForms(ctx context.Context, dryRun bool, pace time.Duration) ([]store.FormMerge, error)
}

type queueSweeper interface {
	SweepQueueEntries(now time.Time, grace time.Duration) (int, error)
}

type copyDropper interface {
	DropIdleCopies(ctx context.Context, idle, pace time.Duration) (store.CopiesDropped, error)
}

const (
	retentionFirst = 5 * time.Minute
	retentionEvery = time.Hour
	retentionPace  = 20 * time.Millisecond
)

func (a *Angelus) retention(ctx context.Context) {
	if _, ok := a.Backend.(formRetainer); !ok {
		return
	}
	var clock passClock
	timer := time.NewTimer(retentionFirst)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		a.runRetentionPass(ctx)
		timer.Reset(clock.next(a.studiersInDoubt()))
	}
}

type passClock struct{ again time.Duration }

func (c *passClock) next(inDoubt bool) time.Duration {
	if !inDoubt {
		c.again = 0
		return retentionEvery
	}
	c.again = min(max(2*c.again, retentionFirst), retentionEvery)
	return c.again
}

func (a *Angelus) studiersInDoubt() bool {
	d, ok := a.Backend.(interface{ StudiersInDoubt() bool })
	return ok && d.StudiersInDoubt()
}

func (a *Angelus) runRetentionPass(ctx context.Context) {
	start := time.Now()
	pass := a.retainForms(ctx, false)
	entries := a.sweepQueueEntries()
	logRetentionPass(pass, entries, time.Since(start))
	a.dropIdleCopies(ctx)
	a.mergeForms(ctx)
}

func (a *Angelus) dropIdleCopies(ctx context.Context) {
	d, ok := a.Backend.(copyDropper)
	if !ok {
		return
	}
	start := time.Now()
	got, err := d.DropIdleCopies(ctx, a.Settings.RequestCopiesIdle(), retentionPace)
	if err != nil && ctx.Err() == nil {
		slog.Warn("request copies of idle figaros", "err", err)
	}
	if got.Channels > 0 {
		slog.Info("request copies of idle figaros dropped", "channels", got.Channels, "freed_bytes", got.Freed, "kept_bytes", got.Aside, "took", time.Since(start))
	}
}

func (a *Angelus) mergeForms(ctx context.Context) {
	mode, err := a.Settings.FormMerge()
	if err != nil {
		slog.Warn("form merge off", "err", err)
	}
	m, ok := a.Backend.(formMerger)
	if !ok || mode == config.RetentionOff {
		return
	}
	start := time.Now()
	forms, err := m.MergeForms(ctx, mode != config.RetentionOn, retentionPace)
	took := time.Since(start)
	figOtel.RecordSweep(ctx, took, attribute.String("phase", "merge_forms"))
	if err != nil {
		slog.Warn("form merge", "err", err)
	}
	segments, versions, bytes := 0, uint64(0), int64(0)
	for _, f := range forms {
		segments += f.Segments
		versions += f.Versions
		bytes += f.Bytes
	}
	slog.Info("form merge pass", "mode", string(mode), "forms", len(forms), "segments", segments, "versions", versions, "bytes_saved", bytes, "took", took)
}

type retentionPass struct {
	Mode    config.Retention
	DryRun  bool
	Forms   []store.FormRetention
	Scanned int
	Err     error
}

func logRetentionPass(pass retentionPass, entries int, took time.Duration) {
	segments := 0
	for _, f := range pass.Forms {
		segments += f.Dropped
	}
	slog.Info("retention pass", "mode", string(pass.Mode), "dry_run", pass.DryRun, "forms_scanned", pass.Scanned, "segments_dropped", segments, "queue_entries_deleted", entries, "took", took)
}

func (a *Angelus) retainForms(ctx context.Context, planOnly bool) retentionPass {
	if !planOnly {
		a.settleStudyIndex()
	}
	mode, err := a.Settings.Retention()
	if err != nil {
		slog.Warn("form retention off", "err", err)
	}
	pass := retentionPass{Mode: mode, DryRun: planOnly || mode != config.RetentionOn, Err: err}
	r, ok := a.Backend.(formRetainer)
	if !ok || mode == config.RetentionOff {
		return pass
	}
	start := time.Now()
	pass.Forms, pass.Scanned, pass.Err = r.RetainFormsCounted(ctx, pass.DryRun, retentionPace)
	took := time.Since(start)
	figOtel.RecordSweep(ctx, took, attribute.String("phase", "retain_forms"))
	var segments int
	var bytes int64
	for _, f := range pass.Forms {
		segments += f.Dropped
		bytes += f.Bytes
	}
	if pass.Err != nil {
		slog.Warn("form retention", "err", pass.Err)
	}
	if len(pass.Forms) == 0 {
		slog.Debug("form retention: nothing to drop", "took", took)
		return pass
	}
	msg := "form history dropped"
	if pass.DryRun {
		msg = "form history droppable (dry run)"
	}
	slog.Info(msg, "forms", len(pass.Forms), "segments", segments, "bytes", bytes, "took", took)
	return pass
}

func (a *Angelus) sweepQueueEntries() int {
	q, ok := a.Backend.(queueSweeper)
	if !ok {
		return 0
	}
	n, err := q.SweepQueueEntries(time.Now(), a.Settings.QueueEntryGrace())
	if err != nil {
		slog.Warn("queue entry sweep", "err", err)
	}
	if n > 0 {
		slog.Info("finished queue entries deleted", "entries", n)
	}
	return n
}

type studyIndexReconciler interface {
	ReconcileStudyIndex() store.StudyIndexAudit
	DroppedStudies() map[string][]string
	SettleDroppedStudy(studier, source string) error
	CollectHusks() int
}

func (a *Angelus) settleStudyIndex() {
	r, ok := a.Backend.(studyIndexReconciler)
	if !ok {
		return
	}
	r.ReconcileStudyIndex()
	a.settleDroppedStudies(r)
	if n := r.CollectHusks(); n > 0 {
		slog.Info("collected husks of deleted forms", "collected", n)
	}
}

func (a *Angelus) settleDroppedStudies(r studyIndexReconciler) {
	fb, ok := a.Backend.(formdelta.Backend)
	if !ok {
		return
	}
	for studier, sources := range r.DroppedStudies() {
		log, err := a.Backend.OpenFigIR(studier)
		if err != nil {
			if errors.Is(err, xwal.ErrUnknownTrunk) {
				for _, source := range sources {
					_ = r.SettleDroppedStudy(studier, source)
				}
			}
			continue
		}
		if err := formdelta.Materialize(fb, studier, log.Read()); err != nil {
			slog.Warn("study index: unread records still owed", "aria", studier, "err", err)
			continue
		}
		for _, source := range sources {
			if err := r.SettleDroppedStudy(studier, source); err != nil {
				slog.Warn("study index: a dropped study not settled", "aria", studier, "form", source, "err", err)
			}
		}
	}
}
