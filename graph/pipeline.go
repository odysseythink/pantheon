package graph

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type SessionInput struct {
	ChatID   string
	Title    string
	Messages []SourceMessage
}

type NotesInput struct {
	FilePath string
	Text     string
}

type BatchFailureError struct {
	Failed int
	Total  int
	First  error
}

func (e *BatchFailureError) Error() string {
	if e.First != nil {
		return fmt.Sprintf("graph: %d of %d extraction batches failed: %v", e.Failed, e.Total, e.First)
	}
	return fmt.Sprintf("graph: %d of %d extraction batches failed", e.Failed, e.Total)
}

func (e *BatchFailureError) Unwrap() error { return e.First }

const (
	OutcomeBusy    = "busy"
	OutcomeFailed  = "failed"
	OutcomePartial = "partial"
	OutcomeAborted = "aborted"
)

type NotesImportError struct {
	Outcome      string
	PartialStats EmissionStats
	Err          error
}

func (e *NotesImportError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("graph: notes import %s: %v", e.Outcome, e.Err)
	}
	return "graph: notes import " + e.Outcome
}

func (e *NotesImportError) Unwrap() error { return e.Err }

func nonNilUsageSteps(in []CallUsage) []CallUsage {
	if in == nil {
		return []CallUsage{}
	}
	return append([]CallUsage{}, in...)
}

func (p *Pipeline) nextStartedMS(t time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	ms := t.UnixMilli()
	if ms <= p.lastStart {
		ms = p.lastStart + 1
	}
	p.lastStart = ms
	return ms
}

// beginFlight registers sourceID as in-flight under an internal cancellable context.
func (p *Pipeline) beginFlight(ctx context.Context, sourceID string) (context.Context, func(), bool) {
	p.mu.Lock()
	if _, ok := p.inFlight[sourceID]; ok {
		p.mu.Unlock()
		return nil, nil, false
	}
	runCtx, cancel := context.WithCancel(ctx)
	p.inFlight[sourceID] = cancel
	p.mu.Unlock()

	cleanup := func() {
		cancel()
		p.mu.Lock()
		delete(p.inFlight, sourceID)
		for k := range p.statuses {
			if k == sourceID || strings.HasPrefix(k, sourceID+"#") {
				delete(p.statuses, k)
			}
		}
		p.mu.Unlock()
	}
	return runCtx, cleanup, true
}

type batchRunSpec struct {
	sourceID          string
	kind              string
	label             string
	jobKey            string
	partIndex         int
	partTotal         int
	extract           func(ctx context.Context, rec func(CallUsage)) (SessionFindings, error)
	mergeSource       func(foldedAt string) MergeSource
	checkSourceExists bool
}

func (p *Pipeline) runOneBatch(runCtx context.Context, b batchRunSpec) (EmissionStats, error) {
	var extSteps, audSteps []CallUsage
	jobStartMs := p.nextStartedMS(p.now())
	startT := p.now()
	modelNameExt := p.models.ExtractorName
	modelNameAud := p.models.AuditorName

	setPhase := func(ph Phase) {
		p.mu.Lock()
		p.statuses[b.jobKey] = RunStatus{
			SourceID:  b.sourceID,
			Kind:      b.kind,
			Label:     b.label,
			PartIndex: b.partIndex,
			PartTotal: b.partTotal,
			Phase:     ph,
			StartedAt: jobStartMs,
			Usage: StageUsagePair{
				Extractor: StageUsage{Model: modelNameExt, Steps: nonNilUsageSteps(extSteps)},
				Auditor:   StageUsage{Model: modelNameAud, Steps: nonNilUsageSteps(audSteps)},
			},
		}
		p.mu.Unlock()
	}

	setPhase(PhaseQueued)
	st, err := p.execBatch(runCtx, b, setPhase, &extSteps, &audSteps)

	p.mu.Lock()
	delete(p.statuses, b.jobKey)
	p.mu.Unlock()

	if p.onUsage != nil {
		u := RunUsage{
			SourceID:   b.sourceID,
			Kind:       b.kind,
			StartedAt:  jobStartMs,
			DurationMs: p.now().Sub(startT).Milliseconds(),
			Usage: StageUsagePair{
				Extractor: StageUsage{Model: modelNameExt, Steps: nonNilUsageSteps(extSteps)},
				Auditor:   StageUsage{Model: modelNameAud, Steps: nonNilUsageSteps(audSteps)},
			},
		}
		if err == nil {
			stCopy := st
			u.Stats = &stCopy
		}
		p.onUsage(u)
	}
	return st, err
}

func (p *Pipeline) execBatch(runCtx context.Context, b batchRunSpec, setPhase func(Phase), extSteps, audSteps *[]CallUsage) (EmissionStats, error) {
	setPhase(PhaseExtracting)
	findings, err := b.extract(runCtx, func(u CallUsage) { *extSteps = append(*extSteps, u) })
	if err != nil {
		return EmissionStats{}, err
	}

	setPhase(PhaseWaiting)
	if err := p.store.lockAudit(runCtx); err != nil {
		return EmissionStats{}, err
	}
	defer p.store.unlockAudit()

	setPhase(PhaseAuditing)
	verdicts, err := p.auditWithUsage(runCtx, AuditRequest{SourceID: b.sourceID, Findings: findings}, func(u CallUsage) { *audSteps = append(*audSteps, u) })
	if err != nil {
		return EmissionStats{}, err
	}

	setPhase(PhaseMerging)
	if err := runCtx.Err(); err != nil {
		return EmissionStats{}, err
	}
	if b.checkSourceExists && p.sourceExists != nil && !p.sourceExists(b.sourceID) {
		return EmissionStats{}, fmt.Errorf("%w: source %s deleted mid-run", ErrNotFound, b.sourceID)
	}
	mergeNow := p.now()
	foldedAt := mergeNow.UTC().Format(time.RFC3339Nano)
	return p.store.Merge(b.sourceID, findings, verdicts, b.mergeSource(foldedAt), mergeNow)
}

func (p *Pipeline) RunSession(ctx context.Context, in SessionInput) (EmissionStats, error) {
	if in.ChatID == "" {
		return EmissionStats{}, errors.New("graph: session chat id must be non-empty")
	}
	if p.models.Extractor == nil || p.models.Auditor == nil {
		return EmissionStats{}, fmt.Errorf("%w: pipeline stage", ErrModelUnavailable)
	}
	if p.sourceExists != nil && !p.sourceExists(in.ChatID) {
		return EmissionStats{}, fmt.Errorf("%w: source %s", ErrNotFound, in.ChatID)
	}

	runCtx, cleanup, ok := p.beginFlight(ctx, in.ChatID)
	if !ok {
		return EmissionStats{}, ErrAlreadyRunning
	}
	defer cleanup()

	entries, err := p.store.ReadCoverage()
	if err != nil {
		return EmissionStats{}, err
	}
	cov := CoverageOf(in.Messages, entries, in.ChatID)
	batches := BatchRuns(cov.Slots, cov.Uncovered, p.chunkTokens)
	if len(batches) == 0 {
		return EmissionStats{}, nil
	}

	totStats := EmissionStats{}
	failCount := 0
	var firstErr error
	aborted := false

	for i, batch := range batches {
		if runCtx.Err() != nil {
			aborted = true
			break
		}
		jobKey := in.ChatID
		partIndex, partTotal := 0, 0
		if len(batches) > 1 {
			jobKey = fmt.Sprintf("%s#%d", in.ChatID, i+1)
			partIndex = i + 1
			partTotal = len(batches)
		}

		batchMsgs := make([]SourceMessage, 0, len(batch))
		batchIDs := map[string]bool{}
		covEntries := make([]CoverageEntry, 0, len(batch))
		for _, slot := range batch {
			batchMsgs = append(batchMsgs, slot.Message)
			if slot.Message.ViewLine != "" {
				batchIDs[slot.Message.ID] = true
			}
			covEntries = append(covEntries, CoverageEntry{ChatID: in.ChatID, FP: slot.FP, Tokens: slot.Tokens})
		}
		view := BuildTranscriptView(batchMsgs, in.Title)

		spec := batchRunSpec{
			sourceID:  in.ChatID,
			kind:      "session",
			jobKey:    jobKey,
			partIndex: partIndex,
			partTotal: partTotal,
			extract: func(c context.Context, rec func(CallUsage)) (SessionFindings, error) {
				return p.extractWithUsage(c, ExtractRequest{SourceID: in.ChatID, ViewText: view, BatchMessageIDs: batchIDs}, rec)
			},
			checkSourceExists: true,
			mergeSource: func(foldedAt string) MergeSource {
				for j := range covEntries {
					covEntries[j].FoldedAt = foldedAt
				}
				return MergeSource{FoldedAt: foldedAt, Coverage: covEntries}
			},
		}

		st, berr := p.runOneBatch(runCtx, spec)
		if berr == nil {
			totStats.Nodes += st.Nodes
			totStats.Chains += st.Chains
			totStats.DroppedChains += st.DroppedChains
			continue
		}
		if runCtx.Err() != nil {
			aborted = true
			break
		}
		failCount++
		if firstErr == nil {
			firstErr = berr
		}
	}

	if runCtx.Err() != nil || aborted {
		cerr := runCtx.Err()
		if cerr == nil {
			cerr = context.Canceled
		}
		return totStats, cerr
	}
	if failCount > 0 {
		return totStats, &BatchFailureError{Failed: failCount, Total: len(batches), First: firstErr}
	}
	return totStats, nil
}

func (p *Pipeline) ImportNotes(ctx context.Context, in NotesInput) (EmissionStats, error) {
	if strings.TrimSpace(in.FilePath) == "" {
		return EmissionStats{}, &NotesImportError{Outcome: OutcomeFailed, Err: errors.New("file path must be non-empty")}
	}
	if p.models.Extractor == nil || p.models.Auditor == nil {
		return EmissionStats{}, &NotesImportError{Outcome: OutcomeFailed, Err: ErrModelUnavailable}
	}
	srcID := NotesSourceID(in.FilePath)
	runCtx, cleanup, ok := p.beginFlight(ctx, srcID)
	if !ok {
		return EmissionStats{}, &NotesImportError{Outcome: OutcomeBusy, PartialStats: EmissionStats{}, Err: ErrAlreadyRunning}
	}
	defer cleanup()

	importedAt := p.now().UTC().Format(time.RFC3339Nano)
	if err := p.store.UpsertSource(NotesSource{ID: srcID, FilePath: in.FilePath, ImportedAt: importedAt}); err != nil {
		return EmissionStats{}, &NotesImportError{Outcome: OutcomeFailed, Err: err}
	}
	chunks := ChunkNotes(in.Text, p.chunkTokens)

	totStats := EmissionStats{}
	okCount, failCount := 0, 0
	var firstErr error
	aborted := false

	for i, chunk := range chunks {
		if runCtx.Err() != nil {
			aborted = true
			break
		}
		jobKey := srcID
		partIndex, partTotal := 0, 0
		partLabel := ""
		if len(chunks) > 1 {
			jobKey = fmt.Sprintf("%s#%d", srcID, i+1)
			partIndex = i + 1
			partTotal = len(chunks)
			partLabel = fmt.Sprintf(" (part %d/%d)", i+1, len(chunks))
		}
		view := "SOURCE: " + in.FilePath + partLabel + "\n\n" + chunk

		spec := batchRunSpec{
			sourceID:  srcID,
			kind:      "notes",
			label:     in.FilePath,
			jobKey:    jobKey,
			partIndex: partIndex,
			partTotal: partTotal,
			extract: func(c context.Context, rec func(CallUsage)) (SessionFindings, error) {
				return p.extractWithUsage(c, ExtractRequest{SourceID: srcID, ViewText: view, BatchMessageIDs: nil}, rec)
			},
			mergeSource: func(_ string) MergeSource {
				return MergeSource{FoldedAt: importedAt, Coverage: nil}
			},
		}

		st, berr := p.runOneBatch(runCtx, spec)
		if berr == nil {
			okCount++
			totStats.Nodes += st.Nodes
			totStats.Chains += st.Chains
			totStats.DroppedChains += st.DroppedChains
			continue
		}
		if runCtx.Err() != nil {
			aborted = true
			break
		}
		failCount++
		if firstErr == nil {
			firstErr = berr
		}
	}

	if runCtx.Err() != nil || aborted {
		cerr := runCtx.Err()
		if cerr == nil {
			cerr = context.Canceled
		}
		return totStats, &NotesImportError{Outcome: OutcomeAborted, PartialStats: totStats, Err: cerr}
	}
	if failCount > 0 {
		outcome := OutcomeFailed
		if okCount > 0 {
			outcome = OutcomePartial
		}
		return totStats, &NotesImportError{Outcome: outcome, PartialStats: totStats, Err: firstErr}
	}
	return totStats, nil
}

func (p *Pipeline) Abort(sourceID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	cancel, ok := p.inFlight[sourceID]
	if ok {
		cancel()
	}
	return ok
}

func (p *Pipeline) IsRunning(sourceID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.inFlight[sourceID]
	return ok
}

func (p *Pipeline) Status() []RunStatus {
	p.mu.Lock()
	out := make([]RunStatus, 0, len(p.statuses))
	for _, st := range p.statuses {
		out = append(out, st)
	}
	p.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt < out[j].StartedAt
		}
		if out[i].SourceID != out[j].SourceID {
			return out[i].SourceID < out[j].SourceID
		}
		return out[i].PartIndex < out[j].PartIndex
	})
	return out
}
