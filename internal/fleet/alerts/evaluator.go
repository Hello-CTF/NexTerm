package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"

	// Quiet-hours zone names must load on hosts without system zoneinfo.
	_ "time/tzdata"
)

const (
	auditSource        = "fleet"
	auditKindFired     = "device_alert_fired"
	auditKindResolved  = "device_alert_resolved"
	attemptTimeout     = 5 * time.Minute
	cleanupEvery       = time.Hour
	warmupIntervals    = 2
	maxThresholdWindow = 15 * time.Minute
	// ownerBackoffAlertAfter is the alert delay after an owner becomes usable again.
	ownerBackoffAlertAfter = 12 * time.Minute
	// maxBaselineAge bounds how old the previous run's last tick may be to serve as the dormancy baseline.
	maxBaselineAge = 24 * time.Hour
)

// Config wires an Evaluator.
type Config struct {
	DB       *gorm.DB
	Interval time.Duration // sync interval I; default 60s
	Now      func() time.Time
	// Presence reports whether the device's control channel is registered; used by the offline rule.
	Presence func(deviceID string) bool
	Logger   *slog.Logger
}

// Evaluator runs alert rules over all devices. Per device, state changes, events and audit rows are
// written in one transaction.
type Evaluator struct {
	db       *gorm.DB
	adb      alertDB
	interval time.Duration
	now      func() time.Time
	presence func(deviceID string) bool
	logger   *slog.Logger
	after    func(time.Duration) <-chan time.Time
	started  int64
	// prevLastTick is the last evaluation time of the previous run (0 on a first deployment); it is read
	// once, by the first evaluating Tick.
	prevLastTick int64
	// ownerWasUnusable and ownerUsableSince are only touched inside Tick.
	ownerWasUnusable map[string]bool
	ownerUsableSince map[string]int64
	tickLoaded       bool

	tickMu      sync.Mutex
	lastCleanup int64
	// lastOnline is the last time Presence reported each device; only touched inside Tick.
	lastOnline map[string]int64

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	running bool
}

func NewEvaluator(cfg Config) (*Evaluator, error) {
	if cfg.DB == nil {
		return nil, errors.New("alerts: database is required")
	}
	e := &Evaluator{
		db: cfg.DB, adb: newAlertDB(cfg.DB), interval: cfg.Interval, now: cfg.Now, presence: cfg.Presence, logger: cfg.Logger,
		after: time.After, lastOnline: map[string]int64{},
		ownerWasUnusable: map[string]bool{}, ownerUsableSince: map[string]int64{},
	}
	if e.interval <= 0 {
		e.interval = DefaultInterval
	}
	if e.now == nil {
		e.now = time.Now
	}
	if e.logger == nil {
		e.logger = slog.Default()
	}
	e.started = e.now().UnixMilli()
	return e, nil
}

type change struct {
	state model.DeviceAlertState
	event *model.DeviceAlertEvent
	audit *model.AuditRow
	// ackFired acknowledges the rule's unacknowledged fired events (the rule was switched off).
	ackFired bool
}

// Tick runs one evaluation pass at the injected clock's current time.
func (e *Evaluator) Tick(ctx context.Context) error {
	e.tickMu.Lock()
	defer e.tickMu.Unlock()
	now := e.now().UnixMilli()
	if now < e.started+warmupIntervals*e.interval.Milliseconds() {
		return nil
	}
	if !e.tickLoaded {
		prev, err := e.adb.loadLastTick(ctx)
		if err != nil {
			return err
		}
		e.prevLastTick, e.tickLoaded = prev, true
	}
	if err := e.adb.deleteRevokedStates(ctx); err != nil {
		return err
	}
	ud := e.adb.q.UserDevice
	devices, err := ud.WithContext(ctx).Where(ud.RevokedAt.IsNull()).Find()
	if err != nil {
		return fmt.Errorf("list alert devices: %w", err)
	}
	settings, err := e.adb.loadSettings(ctx)
	if err != nil {
		return err
	}
	states, err := e.adb.loadStates(ctx)
	if err != nil {
		return err
	}
	off, err := e.loadOffline(ctx)
	if err != nil {
		return err
	}
	unusable, err := e.adb.unusableOwners(ctx)
	if err != nil {
		return err
	}
	e.trackOwners(now, unusable, devices)
	activeIDs := make([]string, 0, len(devices))
	for _, dev := range devices {
		if !unusable[dev.UserID] {
			activeIDs = append(activeIDs, dev.ID)
		}
	}
	metricsByDevice, err := e.loadMetricsBatch(ctx, now, activeIDs)
	if err != nil {
		return err
	}
	var errs []error
	for _, dev := range devices {
		if err := ctx.Err(); err != nil {
			return err
		}
		if unusable[dev.UserID] {
			continue // existing states are kept for when the account is enabled again
		}
		if err := e.evaluateDevice(ctx, now, dev, settings[dev.ID], states, off, metricsByDevice[dev.ID]); err != nil {
			errs = append(errs, fmt.Errorf("device %s: %w", dev.ID, err))
		}
	}
	if now >= e.lastCleanup+cleanupEvery.Milliseconds() {
		if err := e.adb.deleteEventsBefore(ctx, now-EventRetention.Milliseconds()); err != nil {
			errs = append(errs, err)
		} else {
			e.lastCleanup = now
		}
	}
	if err := e.adb.saveLastTick(ctx, now); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// unusableOwners returns the ids of accounts that are disabled or must reset their password, in one query.
func (d alertDB) unusableOwners(ctx context.Context) (map[string]bool, error) {
	u := d.q.AppUser
	rows, err := u.WithContext(ctx).Select(u.ID).
		Where(u.State.In(string(account.StateDisabled), string(account.StateResetRequired))).Find()
	if err != nil {
		return nil, fmt.Errorf("list unusable accounts: %w", err)
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.ID] = true
	}
	return out, nil
}

// trackOwners remembers when each owner became usable again after being skipped, so silence is timed
// from then and a re-enabled account does not alert at once. The state lives in memory only.
func (e *Evaluator) trackOwners(now int64, unusable map[string]bool, devices []*model.UserDevice) {
	for _, dev := range devices {
		owner := dev.UserID
		switch {
		case unusable[owner]:
			e.ownerWasUnusable[owner] = true
		case e.ownerWasUnusable[owner]:
			delete(e.ownerWasUnusable, owner)
			e.ownerUsableSince[owner] = now
		}
	}
}

const metricsBatchDeviceLimit = 500

func (e *Evaluator) loadMetricsBatch(ctx context.Context, now int64, deviceIDs []string) (map[string][]*model.DeviceMetrics, error) {
	if len(deviceIDs) == 0 {
		return nil, nil
	}
	gap := GapTolerance(e.interval)
	from := now - (maxThresholdWindow + gap).Milliseconds()
	m := e.adb.q.DeviceMetrics
	byDevice := make(map[string][]*model.DeviceMetrics, len(deviceIDs))
	for start := 0; start < len(deviceIDs); start += metricsBatchDeviceLimit {
		end := min(start+metricsBatchDeviceLimit, len(deviceIDs))
		rows, err := m.WithContext(ctx).
			Where(m.DeviceID.In(deviceIDs[start:end]...), m.TS.Gte(from), m.TS.Lte(now)).
			Order(m.TS.Asc()).Find()
		if err != nil {
			return nil, fmt.Errorf("read metrics: %w", err)
		}
		for _, r := range rows {
			byDevice[r.DeviceID] = append(byDevice[r.DeviceID], r)
		}
	}
	return byDevice, nil
}

// evaluateDevice runs every rule for one device and commits their changes in a single transaction.
func (e *Evaluator) evaluateDevice(ctx context.Context, now int64, dev *model.UserDevice, set *Settings, states map[stateKey]*model.DeviceAlertState, off *offlineData, rows []*model.DeviceMetrics) error {
	changes := e.thresholdChanges(now, dev, set, states, rows)
	changes = append(changes, e.offlineChanges(now, dev, set, states, off)...)
	if len(changes) == 0 {
		return nil
	}
	err := e.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i := range changes {
			c := &changes[i]
			if c.ackFired {
				if err := e.adb.ackFired(ctx, tx, c.state.DeviceID, c.state.RuleKey, now); err != nil {
					return err
				}
			}
			if err := e.adb.upsertState(ctx, tx, &c.state); err != nil {
				return err
			}
			if c.event != nil {
				if c.event.Kind == KindResolved {
					if err := e.adb.ackFired(ctx, tx, c.event.DeviceID, c.event.RuleKey, now); err != nil {
						return err
					}
				}
				if err := e.adb.insertEvent(ctx, tx, c.event); err != nil {
					return err
				}
			}
			if c.audit != nil {
				if err := store.QueryOn(e.db, tx, e.adb.q.AuditRow.WithContext(ctx)).Create(c.audit); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := range changes {
		s := changes[i].state
		states[stateKey{s.DeviceID, Rule(s.RuleKey)}] = &s
	}
	return nil
}

func (e *Evaluator) thresholdChanges(now int64, dev *model.UserDevice, set *Settings, states map[stateKey]*model.DeviceAlertState, rows []*model.DeviceMetrics) []change {
	gap := GapTolerance(e.interval)
	var out []change
	for _, rule := range ThresholdRules {
		enabled, threshold := ResolveThreshold(rule, set)
		var samples []Sample
		for _, r := range rows {
			if v, ok := metricValue(r, rule); ok {
				samples = append(samples, Sample{TS: r.TS, Value: v})
			}
		}
		verdict, value := Classify(samples, now, threshold, rule.Sustain(), gap)
		prev := State{Status: StatusOK}
		if old := states[stateKey{dev.ID, rule}]; old != nil {
			prev = State{Status: old.Status, Since: old.Since, FiredAt: old.FiredAt, ResolvedAt: old.ResolvedAt, LastValue: old.LastValue}
		}
		next, emit := StepThreshold(prev, StepInput{Now: now, Enabled: enabled, Verdict: verdict, Value: value, Threshold: threshold})
		if emit == nil && sameState(prev, next) {
			continue
		}
		c := change{state: model.DeviceAlertState{
			DeviceID: dev.ID, RuleKey: string(rule), OwnerID: dev.UserID, Status: next.Status,
			Since: next.Since, FiredAt: next.FiredAt, ResolvedAt: next.ResolvedAt, LastValue: next.LastValue, UpdatedAt: now,
		}}
		c.ackFired = !enabled && prev.Status != StatusOK
		if emit != nil {
			c.event, c.audit = buildRecords(now, dev, rule, emit)
		}
		out = append(out, c)
	}
	return out
}

func sameState(a, b State) bool {
	if a.Status != b.Status || a.Since != b.Since || a.FiredAt != b.FiredAt || a.ResolvedAt != b.ResolvedAt || a.RecoveringSince != b.RecoveringSince {
		return false
	}
	if (a.LastValue == nil) != (b.LastValue == nil) {
		return false
	}
	return a.LastValue == nil || *a.LastValue == *b.LastValue
}

type auditPayload struct {
	Action     string   `json:"action"`
	DeviceID   string   `json:"device_id"`
	Rule       string   `json:"rule"`
	Value      *float64 `json:"value,omitempty"`
	Threshold  *float64 `json:"threshold,omitempty"`
	DurationMS *int64   `json:"duration_ms,omitempty"`
	Muted      *bool    `json:"muted,omitempty"`
}

func buildRecords(now int64, dev *model.UserDevice, rule Rule, emit *Emit) (*model.DeviceAlertEvent, *model.AuditRow) {
	value, threshold := emit.Value, emit.Threshold
	ev := &model.DeviceAlertEvent{
		ID: ids.New(), OwnerID: dev.UserID, DeviceID: dev.ID, RuleKey: string(rule), Kind: emit.Kind, TS: now,
		Value: &value, Threshold: &threshold, DurationMS: emit.DurationMS,
	}
	p := auditPayload{Action: "alert_" + emit.Kind, DeviceID: dev.ID, Rule: string(rule), Value: &value, Threshold: &threshold}
	kind := auditKindFired
	var durationMS *int64
	if emit.Kind == KindResolved {
		kind = auditKindResolved
		d := emit.DurationMS
		p.DurationMS, durationMS = &d, &d
	}
	body, _ := json.Marshal(p)
	assetID := dev.ID
	return ev, &model.AuditRow{TS: now, AssetID: &assetID, Source: auditSource, Kind: kind, PayloadJSON: string(body), DurationMS: durationMS, OwnerID: dev.UserID}
}

// Start runs Tick every Interval until Shutdown or ctx ends.
func (e *Evaluator) Start(ctx context.Context) error {
	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return errors.New("alert evaluator has already started")
	}
	e.running = true
	runCtx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	e.done = make(chan struct{})
	done := e.done
	e.mu.Unlock()
	go func() {
		defer close(done)
		for {
			e.attempt(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-e.after(e.interval):
			}
		}
	}()
	return nil
}

func (e *Evaluator) attempt(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	if err := e.Tick(attemptCtx); err != nil && !errors.Is(err, context.Canceled) {
		e.logger.Warn("device alert evaluation failed", "error", err)
	}
}

// Shutdown stops the loop and waits for it to exit.
func (e *Evaluator) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	cancel, done := e.cancel, e.done
	e.cancel, e.done = nil, nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
