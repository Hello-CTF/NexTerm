package production

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/device"
)

const (
	// sessionAggregateDefaultWait is how long a listing waits for hosts
	// that are still answering when the caller names no wait; the rest
	// arrive as terminal://sessions events.
	sessionAggregateDefaultWait = 1500 * time.Millisecond
	sessionAggregateMaxWait     = 5 * time.Second
	// sessionAggregateDevicesTimeout bounds the enumeration of the
	// account's devices, and the server's answer beyond the wait it was
	// given.
	sessionAggregateDevicesTimeout = 2 * time.Second
	// sessionAggregateDevicesScope keeps the server's device listing for a
	// desktop or phone apart from the same account's own listing.
	sessionAggregateDevicesScope = "devices"
)

// AggregateDevice is a device of the requesting account whose terminal
// helper the cross-host session listing may ask through the device bridge.
type AggregateDevice struct {
	ID   string
	Name string
	// Kind is the device's enroll kind, such as local-helper.
	Kind     string
	Platform string
	// Online reports a device connected to the server now; Digest is its
	// supervisor state digest, and HelperInstanceID the random id of its
	// helper state directory ("" from an older agent or server).
	Online           bool
	Digest           string
	HelperInstanceID string
	TerminalEnabled  bool
}

type sessionAggregateRequest struct {
	// WaitMS is how long to wait for hosts that are still answering; zero
	// takes the default, a negative value does not wait, and the result
	// never waits longer than 5 s.
	WaitMS int `json:"waitMs,omitempty"`
}

// sessionAggregateService answers terminal_sessions_aggregate: the attention
// state of the requester's durable sessions on every host it can reach
// without connecting anything new. On a server it also answers GET
// /fleet/sessions, the device part of that listing for a desktop or phone.
type sessionAggregateService struct {
	sessions   *session.Manager
	connector  *productionConnector
	aggregator *session.Aggregator
	// publish is the raw event sink; every emit goes through emit.
	publish func(owner string, update session.AggregateUpdate)
	now     func() time.Time
	// localDigest returns the state digest of this process's own local
	// helper, or "" when it runs none. It is read at listing time because
	// the helper's state directory changes when it migrates.
	localDigest func() string
	// localInstance returns the helper instance id of that same helper, or
	// "" when it runs none. A digest alone does not identify a helper: another
	// machine with the same uid and path has the same one.
	localInstance func() string

	mu sync.Mutex
	// localOK is whether the local host's latest listing answered; a device
	// host that fronts the local helper is hidden only while it holds.
	localOK bool
	closed  bool
	devices map[string]aggregateDeviceListing
	remote  aggregateRemoteListing
	// publishedSigs is the last content signature emitted per owner and host.
	publishedSigs map[string]string
	// epoch discards background results that a reset overtook.
	epoch uint64
	// wg tracks background refreshes.
	wg sync.WaitGroup
}

// aggregateDeviceListing is the last enumeration of one owner's devices.
type aggregateDeviceListing struct {
	at      time.Time
	devices []AggregateDevice
	// good reports that devices came from a successful enumeration; failed
	// that the latest enumeration failed after it.
	good       bool
	failed     bool
	err        error
	refreshing bool
}

// aggregateRemoteListing is the last device listing a desktop or phone got
// from its server.
type aggregateRemoteListing struct {
	at         time.Time
	list       session.AggregateList
	good       bool
	failed     bool
	err        error
	refreshing bool
}

func newSessionAggregateService(sessions *session.Manager, connector *productionConnector, events ipc.Emitter) *sessionAggregateService {
	service := &sessionAggregateService{
		sessions: sessions, connector: connector, devices: make(map[string]aggregateDeviceListing), now: time.Now,
		publish: func(owner string, update session.AggregateUpdate) {
			if events == nil {
				return
			}
			ctx := context.Background()
			if owner != "" {
				ctx = ipc.WithEventOwner(ctx, owner)
			}
			_ = ipc.Emit(ctx, events, ipc.TopicTerminalSessions, update)
		},
	}
	service.aggregator = session.NewAggregator(session.AggregatorConfig{
		Describe: describeAggregateError,
		Publish:  service.emit,
	})
	return service
}

func describeAggregateError(err error) (string, string) {
	var ipcErr *ipc.Error
	if errors.As(terminalIPCError(err), &ipcErr) {
		return string(ipcErr.Code), ipcErr.Message
	}
	return "", err.Error()
}

func (s *sessionAggregateService) register(dispatcher *ipc.Dispatcher) error {
	return ipc.Register(dispatcher, "terminal_sessions_aggregate", func(ctx context.Context, _ *ipc.Call, input sessionAggregateRequest) (session.AggregateList, error) {
		return s.list(productionSessionRequestContext(ctx), input)
	})
}

func aggregateWait(waitMS int) time.Duration {
	switch {
	case waitMS > 0:
		return min(time.Duration(waitMS)*time.Millisecond, sessionAggregateMaxWait)
	case waitMS < 0:
		return 0
	default:
		return sessionAggregateDefaultWait
	}
}

func (s *sessionAggregateService) deviceConfig() *DeviceConnectorConfig {
	if s.connector == nil {
		return nil
	}
	return s.connector.device.Load()
}

func (s *sessionAggregateService) list(ctx context.Context, input sessionAggregateRequest) (session.AggregateList, error) {
	targets, err := s.sessions.AggregateTargetsFor(ctx)
	if err != nil {
		return session.AggregateList{}, terminalIPCError(err)
	}
	owner := ipc.OwnerID(ctx)
	config := s.deviceConfig()
	if config != nil && config.Devices != nil && config.Dial != nil {
		targets = append(targets, s.deviceTargets(ctx, owner, config, targets)...)
	}
	return s.listTargets(ctx, owner, targets, aggregateWait(input.WaitMS), config), nil
}

func (s *sessionAggregateService) listTargets(ctx context.Context, owner string, targets []session.AggregateTarget, wait time.Duration, config *DeviceConnectorConfig) session.AggregateList {
	// A refresh the listing starts can emit before the listing returns; forgetting owner's signatures first lets that
	// emit through, at the cost of at most one repeated update per host per listing.
	s.forgetOwner(owner)
	var (
		remoteList session.AggregateList
		remoteDone chan struct{}
	)
	if config != nil && config.RemoteSessions != nil {
		remoteDone = make(chan struct{})
		go func() {
			defer close(remoteDone)
			remoteList = s.remoteSessions(ctx, config, wait)
		}()
	}
	result := s.aggregator.List(ctx, owner, targets, wait)
	s.forgetUnsettled(owner, result.Hosts)
	if remoteDone != nil {
		<-remoteDone
		result = mergeAggregateLists(result, remoteList)
	}
	return s.filterShared(result)
}

// forgetUnsettled drops the published signature of every host a listing
// answered as stale or pending on owner's event stream. The client now shows
// that answer, so the refresh that settles it must be published even when
// its content equals the last update emitted.
func (s *sessionAggregateService) forgetUnsettled(owner string, hosts []session.AggregateHostStatus) {
	s.mu.Lock()
	s.forgetUnsettledLocked(owner, hosts)
	s.mu.Unlock()
}

func (s *sessionAggregateService) forgetUnsettledLocked(owner string, hosts []session.AggregateHostStatus) {
	for _, host := range hosts {
		if host.Stale || host.Status == session.AggregateHostPending {
			delete(s.publishedSigs, aggregatePublishedKey(owner, host.Key))
		}
	}
}

// forgetOwner drops every published signature on owner's event stream.
func (s *sessionAggregateService) forgetOwner(owner string) {
	prefix := aggregatePublishedKey(owner, "")
	s.mu.Lock()
	for key := range s.publishedSigs {
		if strings.HasPrefix(key, prefix) {
			delete(s.publishedSigs, key)
		}
	}
	s.mu.Unlock()
}

func aggregatePublishedKey(owner, hostKey string) string {
	return owner + "\x00" + hostKey
}

func (s *sessionAggregateService) localHelperInstance() string {
	if s.localInstance == nil {
		return ""
	}
	return s.localInstance()
}

func (s *sessionAggregateService) localHelperDigest() string {
	if s.localDigest == nil {
		return ""
	}
	return s.localDigest()
}

// DeviceSessions answers GET /fleet/sessions: the sessions on userID's
// devices, listed by this server through its own device bridges.
func (p *Production) DeviceSessions(ctx context.Context, userID string, wait time.Duration) (session.AggregateList, error) {
	s := p.Services.sessionAggregate
	if s == nil || userID == "" {
		return session.AggregateList{Hosts: []session.AggregateHostStatus{}, Sessions: []session.AggregateSession{}, Complete: true}, nil
	}
	ctx = ipc.WithUserID(ctx, userID)
	var targets []session.AggregateTarget
	if config := s.deviceConfig(); config != nil && config.Devices != nil && config.Dial != nil {
		targets = s.deviceTargets(ctx, userID, config, nil)
	}
	return s.aggregator.ListScoped(ctx, userID, sessionAggregateDevicesScope, targets, min(wait, sessionAggregateMaxWait)), nil
}

// deviceTargets adds the account's devices that no session of this process
// reaches already. They are listed through the device bridge, so a device
// shows its sessions while no workspace holds it, and a desktop that
// exposes its local terminals shows them while it runs.
func (s *sessionAggregateService) deviceTargets(ctx context.Context, owner string, config *DeviceConnectorConfig, known []session.AggregateTarget) []session.AggregateTarget {
	devices, stale, err := s.accountDevices(ctx, owner, config)
	if err != nil {
		return []session.AggregateTarget{{
			Host:   session.AggregateHost{Key: session.AggregateKeyDevice + "*", Kind: session.KindDevice, Name: msg.T("Device list")},
			Failed: err,
		}}
	}
	have := make(map[string]bool, len(known))
	for _, target := range known {
		have[target.Host.Key] = true
	}
	targets := make([]session.AggregateTarget, 0, len(devices))
	for _, listed := range devices {
		host := session.AggregateHost{
			Key: session.AggregateKeyDevice + listed.ID, Kind: session.KindDevice, Name: listed.Name,
			DeviceID: listed.ID, DeviceKind: listed.Kind, StateDigest: listed.Digest,
			HelperInstanceID: listed.HelperInstanceID,
		}
		if listed.ID == "" || have[host.Key] {
			continue
		}
		target := session.AggregateTarget{Host: host, Stale: stale}
		switch {
		case !listed.TerminalEnabled:
			target.Failed = ipc.NewError(ipc.CodeForbidden, msg.T("The device has disabled terminal access"))
		case !listed.Online || listed.Digest == "":
			target.Offline = true
		default:
			dial, check := config.Dial, config.CheckDevice
			deviceID, digest, platform := listed.ID, listed.Digest, listed.Platform
			target.List = func(ctx context.Context) ([]base.DurableDescriptor, error) {
				// The device list may be older than the owner, revocation
				// and terminal switch it was made under.
				if check != nil {
					if err := check(ctx, owner, deviceID); err != nil {
						return nil, err
					}
				}
				transport := device.New(deviceID, digest, func(ctx context.Context, purpose string) (net.Conn, error) {
					return dial(ctx, deviceID, purpose)
				}, 0, platform)
				return transport.Provider().ListDurableDescriptors(ctx)
			}
		}
		targets = append(targets, target)
	}
	return targets
}

// accountDevices enumerates the owner's devices. A good answer is reused for
// the aggregate cache lifetime, and after it answers at once while a
// background refresh replaces it, so only an owner's first listing waits for
// the enumeration. When a refresh fails the last good devices stay in use,
// reported stale; the enumeration fails only without any good answer.
func (s *sessionAggregateService) accountDevices(ctx context.Context, owner string, config *DeviceConnectorConfig) ([]AggregateDevice, bool, error) {
	now := s.now()
	s.mu.Lock()
	for key, listing := range s.devices {
		if now.Sub(listing.at) >= session.DefaultAggregateRetain && !listing.refreshing {
			delete(s.devices, key)
		}
	}
	cached, ok := s.devices[owner]
	if ok && cached.good {
		if now.Sub(cached.at) >= session.DefaultAggregateTTL && !cached.refreshing && s.startLocked() {
			cached.refreshing = true
			s.devices[owner] = cached
			epoch := s.epoch
			go func() {
				defer s.wg.Done()
				s.enumerateDevices(context.WithoutCancel(ctx), owner, config, epoch)
			}()
		}
		s.mu.Unlock()
		return cached.devices, cached.failed, nil
	}
	epoch := s.epoch
	s.mu.Unlock()
	return s.enumerateDevices(ctx, owner, config, epoch)
}

func (s *sessionAggregateService) enumerateDevices(ctx context.Context, owner string, config *DeviceConnectorConfig, epoch uint64) ([]AggregateDevice, bool, error) {
	listCtx, cancel := context.WithTimeout(ctx, sessionAggregateDevicesTimeout)
	defer cancel()
	devices, err := config.Devices(listCtx, owner)
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.devices[owner]
	next := aggregateDeviceListing{at: s.now(), devices: devices, good: err == nil, err: err}
	if err != nil && previous.good {
		next.devices, next.good, next.failed = previous.devices, true, true
	}
	if epoch == s.epoch {
		s.devices[owner] = next
	}
	if next.good {
		return next.devices, next.failed, nil
	}
	return nil, false, err
}

// remoteSessions returns the device listing of the linked server account,
// asking the server once for every device instead of dialing each. A good
// answer is reused for the cache lifetime, and after it, or while some of
// its devices had not answered yet, answers at once while a background
// refresh publishes each device as terminal://sessions.
func (s *sessionAggregateService) remoteSessions(ctx context.Context, config *DeviceConnectorConfig, wait time.Duration) session.AggregateList {
	now := s.now()
	s.mu.Lock()
	cached := s.remote
	if cached.good && now.Sub(cached.at) < session.DefaultAggregateRetain {
		result := markRemoteStale(cached.list, cached.failed || now.Sub(cached.at) >= session.DefaultAggregateTTL)
		// publishRemote emits on the empty owner's stream; forget before the
		// refresh below can emit.
		s.forgetUnsettledLocked("", result.Hosts)
		due := now.Sub(cached.at) >= session.DefaultAggregateTTL || !cached.list.Complete
		if due && !cached.refreshing && s.startLocked() {
			s.remote.refreshing = true
			epoch := s.epoch
			go func() {
				defer s.wg.Done()
				if list, current := s.fetchRemote(context.WithoutCancel(ctx), config, sessionAggregateDefaultWait, epoch); current {
					s.publishRemote(list)
				}
			}()
		}
		s.mu.Unlock()
		return result
	}
	epoch := s.epoch
	s.mu.Unlock()
	list, _ := s.fetchRemote(ctx, config, wait, epoch)
	s.forgetUnsettled("", list.Hosts)
	return list
}

// fetchRemote asks the server and records its answer. current is false when a
// reset overtook the request, whose answer then belongs to another account.
func (s *sessionAggregateService) fetchRemote(ctx context.Context, config *DeviceConnectorConfig, wait time.Duration, epoch uint64) (session.AggregateList, bool) {
	fetchCtx, cancel := context.WithTimeout(ctx, wait+sessionAggregateDevicesTimeout)
	defer cancel()
	list, err := config.RemoteSessions(fetchCtx, int(wait/time.Millisecond))
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.remote
	next := aggregateRemoteListing{at: s.now(), list: list, good: err == nil, err: err}
	if err != nil && previous.good {
		next.list, next.good, next.failed = previous.list, true, true
	}
	current := epoch == s.epoch
	if current {
		s.remote = next
	}
	if next.good {
		return markRemoteStale(next.list, next.failed), current
	}
	failed := session.AggregateHostStatus{
		AggregateHost: session.AggregateHost{Key: session.AggregateKeyDevice + "*", Kind: session.KindDevice, Name: msg.T("Device list")},
		Status:        session.AggregateHostFailed,
		AnsweredAt:    next.at.UnixMilli(),
	}
	failed.ErrorCode, failed.Error = describeAggregateError(err)
	return session.AggregateList{Hosts: []session.AggregateHostStatus{failed}, Sessions: []session.AggregateSession{}}, current
}

// aggregateUpdateSignature identifies what one host update tells the UI, apart from volatile timestamps and session order.
func aggregateUpdateSignature(host session.AggregateHostStatus, sessions []session.AggregateSession) string {
	host.FetchedAt, host.AnsweredAt = 0, 0
	ordered := append([]session.AggregateSession(nil), sessions...)
	for i := range ordered {
		ordered[i].LastOutputAt = 0
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].TabID < ordered[j].TabID })
	rawHost, _ := json.Marshal(host)
	rawSessions, _ := json.Marshal(ordered)
	sum := sha256.Sum256(append(append(rawHost, 0), rawSessions...))
	return hex.EncodeToString(sum[:])
}

// publishRemote publishes each device of a refreshed server listing, so a
// client that showed the earlier answer fills in the rest. emit drops hosts whose content did not change.
func (s *sessionAggregateService) publishRemote(next session.AggregateList) {
	sessionsByHost := make(map[string][]session.AggregateSession)
	for _, item := range next.Sessions {
		sessionsByHost[item.HostKey] = append(sessionsByHost[item.HostKey], item)
	}
	for _, host := range next.Hosts {
		sessions := sessionsByHost[host.Key]
		if sessions == nil {
			sessions = []session.AggregateSession{}
		}
		s.emit("", session.AggregateUpdate{Host: host, Sessions: sessions})
	}
}

// noteLocalHost records the local host's latest listing status.
func (s *sessionAggregateService) noteLocalHost(host session.AggregateHostStatus) {
	if host.Key != session.AggregateKeyLocal {
		return
	}
	s.mu.Lock()
	s.localOK = host.Status == session.AggregateHostOK
	s.mu.Unlock()
}

func (s *sessionAggregateService) localListed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localOK
}

// filterShared is the one rule for a listing that may carry device hosts
// fronting this process's own helper: they are left out while the local host
// is listed, and helper digests and instance ids never leave the service.
func (s *sessionAggregateService) filterShared(list session.AggregateList) session.AggregateList {
	for _, host := range list.Hosts {
		s.noteLocalHost(host)
	}
	return clearHostDigests(withoutLocalHelper(list, s.localHelperDigest(), s.localHelperInstance(), s.localListed()))
}

// emit is the single choke point of every terminal://sessions event: it
// drops an update of a device host that the local host lists already,
// clears the helper identity of the rest, and skips unchanged host content.
func (s *sessionAggregateService) emit(owner string, update session.AggregateUpdate) {
	s.noteLocalHost(update.Host)
	filtered := s.filterShared(session.AggregateList{
		Hosts: []session.AggregateHostStatus{update.Host}, Sessions: update.Sessions, Complete: true,
	})
	if len(filtered.Hosts) == 0 {
		return
	}
	update.Host = filtered.Hosts[0]
	sig := aggregateUpdateSignature(update.Host, update.Sessions)
	key := aggregatePublishedKey(owner, update.Host.Key)
	s.mu.Lock()
	if s.publishedSigs[key] == sig {
		s.mu.Unlock()
		return
	}
	if s.publishedSigs == nil {
		s.publishedSigs = make(map[string]string)
	}
	s.publishedSigs[key] = sig
	s.mu.Unlock()
	s.publish(owner, update)
}

// markRemoteStale reports an earlier server answer as stale: its devices
// were listed before the cache lifetime, or the latest refresh failed.
func markRemoteStale(list session.AggregateList, stale bool) session.AggregateList {
	if !stale {
		return list
	}
	hosts := make([]session.AggregateHostStatus, len(list.Hosts))
	for index, host := range list.Hosts {
		if host.Status == session.AggregateHostOK {
			host.Stale = true
		}
		hosts[index] = host
	}
	list.Hosts, list.Complete = hosts, false
	return list
}

// mergeAggregateLists adds the server's device listing to this client's:
// a device a session here reaches is listed through that session, and a
// session reached both ways is listed once.
func mergeAggregateLists(local, remote session.AggregateList) session.AggregateList {
	have := make(map[string]bool, len(local.Hosts))
	for _, host := range local.Hosts {
		have[host.Key] = true
	}
	seen := make(map[string]bool, len(local.Sessions))
	for _, item := range local.Sessions {
		seen[item.TabID] = true
	}
	merged := session.AggregateList{
		Hosts:    append([]session.AggregateHostStatus{}, local.Hosts...),
		Sessions: append([]session.AggregateSession{}, local.Sessions...),
		Complete: local.Complete && remote.Complete,
	}
	added := make(map[string]bool, len(remote.Hosts))
	for _, host := range remote.Hosts {
		if have[host.Key] {
			continue
		}
		added[host.Key] = true
		merged.Hosts = append(merged.Hosts, host)
	}
	for _, item := range remote.Sessions {
		if !added[item.HostKey] || seen[item.TabID] {
			continue
		}
		seen[item.TabID] = true
		merged.Sessions = append(merged.Sessions, item)
	}
	return merged
}

// withoutDevice leaves deviceID's host and sessions out of a server listing:
// a desktop lists its own exposed local terminals locally.
func withoutDevice(list session.AggregateList, deviceID string) session.AggregateList {
	if deviceID == "" {
		return list
	}
	key := session.AggregateKeyDevice + deviceID
	result := session.AggregateList{Hosts: []session.AggregateHostStatus{}, Sessions: []session.AggregateSession{}, Complete: list.Complete}
	for _, host := range list.Hosts {
		if host.Key != key {
			result.Hosts = append(result.Hosts, host)
		}
	}
	for _, item := range list.Sessions {
		if item.HostKey != key {
			result.Sessions = append(result.Sessions, item)
		}
	}
	return result
}

// onSyncLinkChanged is the desktop's single sync link callback (the sync
// service keeps one): a switch to another account stops exposing local
// terminals at once, and the device listing, which belongs to the linked
// account, starts over.
func onSyncLinkChanged(reconcileExposure func(), aggregate *sessionAggregateService) func() {
	return func() {
		if reconcileExposure != nil {
			reconcileExposure()
		}
		if aggregate != nil {
			aggregate.reset()
		}
	}
}

// startLocked admits one background refresh unless the service shut down.
// The caller holds s.mu.
func (s *sessionAggregateService) startLocked() bool {
	if s.closed {
		return false
	}
	s.wg.Add(1)
	return true
}

// reset drops every cached listing, for example after the linked account
// changed; background refreshes still running are discarded.
func (s *sessionAggregateService) reset() {
	s.mu.Lock()
	s.epoch++
	s.devices = make(map[string]aggregateDeviceListing)
	s.remote = aggregateRemoteListing{}
	s.publishedSigs = nil
	s.mu.Unlock()
	s.aggregator.Reset()
}

func (s *sessionAggregateService) shutdown(context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.aggregator.Close()
	// Background refreshes are bounded by their timeouts.
	s.wg.Wait()
	return nil
}

// withoutLocalHelper leaves out the device hosts that front the local helper,
// and their sessions: the local host lists them. A device host is that helper
// only when its state digest and helper instance id are both non-empty and
// equal to the local ones; the digest alone is the same on another machine
// with the same uid and path, and an older agent or server sends no id, so
// either missing keeps the device route (at worst a helper is listed twice).
// Only a local host that is listed (localListed) makes a device host
// redundant, so a helper not listed locally keeps its device route.
func withoutLocalHelper(list session.AggregateList, digest, instance string, localListed bool) session.AggregateList {
	if digest == "" || instance == "" || !localListed {
		return list
	}
	drop := make(map[string]bool)
	for _, host := range list.Hosts {
		if host.Kind == session.KindDevice && host.StateDigest == digest && host.HelperInstanceID == instance {
			drop[host.Key] = true
		}
	}
	if len(drop) == 0 {
		return list
	}
	result := session.AggregateList{Hosts: []session.AggregateHostStatus{}, Sessions: []session.AggregateSession{}, Complete: list.Complete}
	for _, host := range list.Hosts {
		if !drop[host.Key] {
			result.Hosts = append(result.Hosts, host)
		}
	}
	for _, item := range list.Sessions {
		if !drop[item.HostKey] {
			result.Sessions = append(result.Sessions, item)
		}
	}
	return result
}

// clearHostDigests removes the helper digests and instance ids before a listing reaches a UI.
func clearHostDigests(list session.AggregateList) session.AggregateList {
	hosts := make([]session.AggregateHostStatus, len(list.Hosts))
	for index, host := range list.Hosts {
		host.StateDigest = ""
		host.HelperInstanceID = ""
		hosts[index] = host
	}
	list.Hosts = hosts
	return list
}
