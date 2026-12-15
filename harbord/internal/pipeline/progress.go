package pipeline

import (
	"context"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
)

// phaseWeights split a job's overall fraction between its phases; downloads dominate.
var phaseWeights = map[string]float64{
	model.PhaseCheck:     0.02,
	model.PhasePreflight: 0.02,
	model.PhaseDownload:  0.80,
	model.PhaseVerify:    0.06,
	model.PhaseBuild:     0.05,
	model.PhaseActivate:  0.02,
	model.PhaseHealth:    0.02,
	model.PhaseCleanup:   0.01,
}

func phaseSpan(phases []model.JobPhaseState, name string) (base, width float64) {
	var total float64
	for _, ph := range phases {
		total += phaseWeights[ph.Phase]
	}
	if total == 0 {
		return 0, 1
	}
	for _, ph := range phases {
		w := phaseWeights[ph.Phase] / total
		if ph.Phase == name {
			return base, w
		}
		base += w
	}
	return base, 0
}

func phaseBase(phases []model.JobPhaseState, name string) float64 {
	b, _ := phaseSpan(phases, name)
	return b
}

type progressEvent struct {
	JobID    string            `json:"job_id"`
	StockID  string            `json:"stock_id"`
	Phase    string            `json:"phase"`
	Progress model.JobProgress `json:"progress"`
}

// progress returns the callback adapters report a phase's progress through. It keeps the job's progress current,
// publishes job.progress at most once a second and saves the job every few seconds.
func (p *Pipeline) progress(h *handle, phase string) core.Progress {
	return func(done, total int64, msg string) {
		now := time.Now()
		p.mu.Lock()
		d := &h.doc
		pr := model.JobProgress{BytesDone: done}
		if total >= 0 {
			t := total
			pr.BytesTotal = &t
		}
		if msg != "" {
			m := msg
			pr.Message = &m
		}
		base, width := phaseSpan(d.Phases, phase)
		f := base
		if total > 0 {
			frac := float64(done) / float64(total)
			if frac > 1 {
				frac = 1
			}
			f += width * frac
		}
		pr.Fraction = &f
		if phase == model.PhaseDownload {
			if !h.rateAt.IsZero() && now.Sub(h.rateAt) >= 500*time.Millisecond && done >= h.rateDone {
				inst := float64(done-h.rateDone) / now.Sub(h.rateAt).Seconds()
				if h.rate == 0 {
					h.rate = inst
				} else {
					h.rate = 0.7*h.rate + 0.3*inst
				}
				h.rateAt, h.rateDone = now, done
			} else if h.rateAt.IsZero() || done < h.rateDone {
				h.rateAt, h.rateDone = now, done
			}
			if h.rate > 0 {
				bps := int64(h.rate)
				pr.RateBps = &bps
				if total > 0 && total >= done {
					eta := int64(float64(total-done) / h.rate)
					pr.EtaSeconds = &eta
				}
			}
		}
		d.Progress = pr
		publish := now.Sub(h.lastPub) >= time.Second || (total > 0 && done >= total)
		if publish {
			h.lastPub = now
		}
		ev := progressEvent{JobID: d.ID, StockID: d.StockID, Phase: phase, Progress: pr}
		persist := now.Sub(h.lastSave) >= 5*time.Second
		if persist {
			h.lastSave = now
		}
		p.mu.Unlock()
		if publish {
			p.publish(events.JobProgress, ev)
		}
		if persist {
			p.save(context.Background(), h, "")
		}
	}
}
