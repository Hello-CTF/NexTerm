package production

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/logmask"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type diagnosticsCaptureDTO struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
	TimeMs    int64  `json:"timeMs"`
	Archive   string `json:"archive,omitempty"`
}

type diagnosticsStatusDTO struct {
	Armed         bool                    `json:"armed"`
	Active        bool                    `json:"active"`
	ActiveDir     string                  `json:"activeDir,omitempty"`
	Root          string                  `json:"root"`
	CanOpenFolder bool                    `json:"canOpenFolder"`
	Captures      []diagnosticsCaptureDTO `json:"captures"`
}

type diagnosticsArmRequest struct {
	Armed bool `json:"armed"`
}

type diagnosticsPathRequest struct {
	Path string `json:"path"`
}

type diagnosticsPackRequest struct {
	Path string `json:"path"`
	// WithoutNames makes the archive even if the names to mask cannot be read; the user was asked.
	WithoutNames bool `json:"withoutNames,omitempty"`
}

type diagnosticsPackDTO struct {
	// Path is empty when nothing was packed because the names to mask could not be read.
	Path string `json:"path"`
	// Recording says that the capture goes on; the archive holds everything up to UntilMs.
	Recording bool  `json:"recording"`
	UntilMs   int64 `json:"untilMs"`
	// NamesMissing says that the names to mask could not be read. With a path the archive was made without them.
	NamesMissing bool `json:"namesMissing,omitempty"`
}

// diagnosticsSaveRequest copies an archive to where the user can reach it: a staged download in the browser, the app
// downloads folder on a phone or tablet, the chosen file on a desktop.
type diagnosticsSaveRequest struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

// diagnosticsFrontendReport is one performance window (or the start line) sent by the web view while a capture
// runs. Everything is numbers or short names; the server re-encodes it field by field instead of storing the raw
// request, so nothing free-form can reach the capture folder. A pointer is nil when the page did not measure the value,
// which is not the same as zero.
type diagnosticsFrontendReport struct {
	Kind          string                  `json:"kind"`
	Agent         string                  `json:"agent,omitempty"`
	Navigation    string                  `json:"navigation,omitempty"`   // start only: navigate, reload, back_forward
	PreviousPage  string                  `json:"previousPage,omitempty"` // start only: none, closed, lost
	ViewWidth     float64                 `json:"viewWidth,omitempty"`
	ViewHeight    float64                 `json:"viewHeight,omitempty"`
	WindowMs      float64                 `json:"windowMs,omitempty"`
	LagMaxMs      *float64                `json:"lagMaxMs,omitempty"`
	LagP95Ms      *float64                `json:"lagP95Ms,omitempty"`
	Fps           *float64                `json:"fps,omitempty"`
	MaxFrameGapMs *float64                `json:"maxFrameGapMs,omitempty"`
	Mutations     float64                 `json:"mutations,omitempty"`
	DomChurn      []diagnosticsNamedValue `json:"domChurn,omitempty"`
	Animations    *float64                `json:"animations,omitempty"`
	IPC           []diagnosticsNamedValue `json:"ipc,omitempty"`
	Events        []diagnosticsNamedValue `json:"events,omitempty"`
	StoreSets     float64                 `json:"storeSets,omitempty"`
	StoreKeys     []diagnosticsNamedValue `json:"storeKeys,omitempty"`
	DomNodes      *float64                `json:"domNodes,omitempty"`
	Xterms        *float64                `json:"xterms,omitempty"`
	Hidden        *bool                   `json:"hidden,omitempty"`
	Focused       *bool                   `json:"focused,omitempty"`
	LongTasks     *float64                `json:"longTasks,omitempty"`
	LongTaskMsMax *float64                `json:"longTaskMsMax,omitempty"`
	HeapUsedMB    *float64                `json:"heapUsedMB,omitempty"`
}

type diagnosticsNamedValue struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

const (
	diagnosticsMaxItems = 24
)

func given(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}

// oneOf returns value when it is one of the allowed words and nothing otherwise.
func oneOf(value string, allowed ...string) string {
	if slices.Contains(allowed, value) {
		return value
	}
	return ""
}

func finiteNumbers(values ...float64) bool {
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return false
		}
	}
	return true
}

func sanitizeNamed(items []diagnosticsNamedValue) ([]diagnosticsNamedValue, bool) {
	if len(items) > diagnosticsMaxItems {
		items = items[:diagnosticsMaxItems]
	}
	out := make([]diagnosticsNamedValue, 0, len(items))
	for _, item := range items {
		if !finiteNumbers(item.Value) {
			return nil, false
		}
		out = append(out, diagnosticsNamedValue{Name: diagcapture.CleanLabel(item.Name), Value: item.Value})
	}
	return out, true
}

// encode validates the report and returns the JSON line to store.
func (r diagnosticsFrontendReport) encode() ([]byte, error) {
	if r.Kind != "start" && r.Kind != "window" {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Invalid frontend performance data type"))
	}
	if !finiteNumbers(r.ViewWidth, r.ViewHeight, r.WindowMs, given(r.LagMaxMs), given(r.LagP95Ms), given(r.Fps), given(r.MaxFrameGapMs),
		r.Mutations, given(r.Animations), r.StoreSets, given(r.DomNodes), given(r.Xterms), given(r.LongTasks), given(r.LongTaskMsMax), given(r.HeapUsedMB)) {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The frontend performance data contains an invalid number"))
	}
	var ok bool
	if r.DomChurn, ok = sanitizeNamed(r.DomChurn); !ok {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The frontend performance data contains an invalid number"))
	}
	if r.Events, ok = sanitizeNamed(r.Events); !ok {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The frontend performance data contains an invalid number"))
	}
	if r.IPC, ok = sanitizeNamed(r.IPC); !ok {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The frontend performance data contains an invalid number"))
	}
	if r.StoreKeys, ok = sanitizeNamed(r.StoreKeys); !ok {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The frontend performance data contains an invalid number"))
	}
	r.Agent = diagcapture.CleanLabel(r.Agent)
	r.Navigation = oneOf(r.Navigation, "navigate", "reload", "back_forward", "prerender")
	r.PreviousPage = oneOf(r.PreviousPage, "none", "closed", "lost")
	line, err := json.Marshal(struct {
		TimeMs int64 `json:"t"`
		diagnosticsFrontendReport
	}{TimeMs: time.Now().UnixMilli(), diagnosticsFrontendReport: r})
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the frontend performance data"), err)
	}
	return line, nil
}

type diagnosticsService struct {
	paths      platform.Paths
	desktop    bool
	openPath   func(string) error
	revealPath func(string) error
	activeDir  func() string
	staged     StagedBlobResolver
	names      func(context.Context) ([]logmask.Name, error)
}

func newDiagnosticsService(dataDir string, desktop bool, staged StagedBlobResolver, database *store.Store) *diagnosticsService {
	return &diagnosticsService{
		paths:      platform.NewPaths(dataDir),
		desktop:    desktop,
		staged:     staged,
		names:      func(ctx context.Context) ([]logmask.Name, error) { return privateNames(ctx, database) },
		openPath:   diagcapture.OpenFolder,
		revealPath: diagcapture.RevealFile,
		activeDir: func() string {
			if session := diagcapture.Active(); session != nil {
				return session.Dir()
			}
			return ""
		},
	}
}

// authorize limits the commands to the desktop user, an explicitly open deployment, or a server superadmin:
// the capture settings and archives are process-wide, not per account.
func (s *diagnosticsService) authorize(ctx context.Context) error {
	if s.desktop || owner.OpenAccess(ctx) {
		return nil
	}
	if role, ok := ipc.RoleFromContext(ctx); ok && role == "superadmin" {
		return nil
	}
	return ipc.NewError(ipc.CodeForbidden, msg.T("Only super administrators can use diagnostics"))
}

func (s *diagnosticsService) status() (diagnosticsStatusDTO, error) {
	captures, err := diagcapture.List(s.paths)
	if err != nil {
		return diagnosticsStatusDTO{}, err
	}
	result := diagnosticsStatusDTO{
		Armed:         diagcapture.IsArmed(s.paths),
		Root:          diagcapture.Root(s.paths),
		CanOpenFolder: s.desktop && diagcapture.CanOpenFolder(),
		Captures:      make([]diagnosticsCaptureDTO, 0, len(captures)),
	}
	if dir := s.activeDir(); dir != "" {
		result.Active, result.ActiveDir = true, dir
	}
	for _, c := range captures {
		result.Captures = append(result.Captures, diagnosticsCaptureDTO(c))
	}
	return result, nil
}

func diagnosticsIPCError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return ipc.WrapError(ipc.CodeNotFound, msg.T("The diagnostics data does not exist"), err)
	default:
		return ipc.WrapError(ipc.CodeBadParam, msg.Sprintf("The diagnostics data path is invalid: %s", err.Error()), err)
	}
}

// packError keeps the reason and says what still stands: a failed pack changes nothing.
func (s *diagnosticsService) packError(err error, dir string) error {
	if _, resolveErr := diagcapture.ResolveCapture(s.paths, dir); resolveErr != nil {
		return ipc.WrapError(ipc.CodeNotFound, msg.T("The debug record was deleted while it was being packaged"), err)
	}
	if active := s.activeDir(); active != "" && filepath.Base(active) == filepath.Base(dir) {
		return ipc.WrapError(ipc.CodeIO, msg.Sprintf("Packaging failed: %s. The recording continues and the earlier archive is unchanged.", err.Error()), err)
	}
	return ipc.WrapError(ipc.CodeIO, msg.Sprintf("Packaging failed: %s. The earlier archive is unchanged.", err.Error()), err)
}

func (s *diagnosticsService) saveArchive(ctx context.Context, input diagnosticsSaveRequest) error {
	archive, err := diagcapture.ResolveArchive(s.paths, input.Path)
	if err != nil {
		return diagnosticsIPCError(err)
	}
	if strings.TrimSpace(input.Target) == "" {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The save path is empty"))
	}
	source, err := os.Open(archive)
	if err != nil {
		return diagnosticsIPCError(err)
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return diagnosticsIPCError(err)
	}
	target, err := resolveStagedLocalPath(ctx, s.staged, input.Target)
	if err != nil {
		return err
	}
	limit, release, err := reserveStagedWrite(ctx, s.staged, target, info.Size())
	if err != nil {
		return err
	}
	defer release()
	if limit > 0 && info.Size() > limit {
		return ipc.NewError(ipc.CodeIO, msg.T("The archive is larger than the download area of the server allows. Copy it from the server instead."))
	}
	if existing, err := os.Stat(target); err == nil && os.SameFile(existing, info) {
		return nil // the user picked the archive itself
	}
	if err := atomicfile.Write(target, 0o600, func(w io.Writer) error {
		_, err := io.Copy(w, source)
		return err
	}); err != nil {
		return ipc.WrapError(ipc.CodeIO, msg.Sprintf("Unable to save the archive: %s", err.Error()), err)
	}
	return nil
}

func registerDiagnosticsCommands(dispatcher *ipc.Dispatcher, s *diagnosticsService) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "diagnostics_status", func(ctx context.Context, _ *ipc.Call, _ struct{}) (diagnosticsStatusDTO, error) {
				if err := s.authorize(ctx); err != nil {
					return diagnosticsStatusDTO{}, err
				}
				return s.status()
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_arm", func(ctx context.Context, _ *ipc.Call, input diagnosticsArmRequest) (diagnosticsStatusDTO, error) {
				if err := s.authorize(ctx); err != nil {
					return diagnosticsStatusDTO{}, err
				}
				var err error
				if input.Armed {
					err = diagcapture.Arm(s.paths)
				} else {
					err = diagcapture.Disarm(s.paths)
				}
				if err != nil {
					return diagnosticsStatusDTO{}, ipc.WrapError(ipc.CodeIO, msg.Sprintf("Unable to update the debug mode switch: %s", err.Error()), err)
				}
				return s.status()
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_open_folder", func(ctx context.Context, _ *ipc.Call, input diagnosticsPathRequest) (any, error) {
				if err := s.authorize(ctx); err != nil {
					return nil, err
				}
				if !s.desktop {
					return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Web mode cannot open folders on the server. Use \"Package\", then \"Save\" to download the archive."))
				}
				target := diagcapture.Root(s.paths)
				if input.Path != "" {
					resolved, err := diagcapture.ResolveCapture(s.paths, input.Path)
					if err != nil {
						return nil, diagnosticsIPCError(err)
					}
					target = resolved
				} else if err := os.MkdirAll(target, 0o700); err != nil {
					return nil, ipc.WrapError(ipc.CodeIO, msg.Sprintf("Unable to create the diagnostics folder: %s", err.Error()), err)
				}
				if err := s.openPath(target); err != nil {
					return nil, ipc.WrapError(ipc.CodeInternal, msg.Sprintf("Unable to open the folder: %s", err.Error()), err)
				}
				return nil, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_reveal_archive", func(ctx context.Context, _ *ipc.Call, input diagnosticsPathRequest) (any, error) {
				if err := s.authorize(ctx); err != nil {
					return nil, err
				}
				if !s.desktop {
					return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Web mode cannot open folders on the server"))
				}
				archive, err := diagcapture.ResolveArchive(s.paths, input.Path)
				if err != nil {
					return nil, diagnosticsIPCError(err)
				}
				if err := s.revealPath(archive); err != nil {
					return nil, ipc.WrapError(ipc.CodeInternal, msg.Sprintf("Unable to reveal the archive in the folder: %s", err.Error()), err)
				}
				return nil, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_pack", func(ctx context.Context, _ *ipc.Call, input diagnosticsPackRequest) (diagnosticsPackDTO, error) {
				if err := s.authorize(ctx); err != nil {
					return diagnosticsPackDTO{}, err
				}
				if _, err := diagcapture.ResolveCapture(s.paths, input.Path); err != nil {
					return diagnosticsPackDTO{}, diagnosticsIPCError(err)
				}
				names, namesErr := namesToMask(ctx, s.names)
				packed, err := diagcapture.Pack(ctx, s.paths, input.Path, diagcapture.Names{Known: names, Incomplete: namesErr != nil, AllowIncomplete: input.WithoutNames})
				if errors.Is(err, diagcapture.ErrNamesIncomplete) {
					return diagnosticsPackDTO{NamesMissing: true}, nil
				}
				if err != nil {
					return diagnosticsPackDTO{}, s.packError(err, input.Path)
				}
				return diagnosticsPackDTO{Path: packed.Path, Recording: packed.Recording, UntilMs: packed.At.UnixMilli(), NamesMissing: packed.NamesMissing}, nil
			})
		},
	}
	registrations = append(registrations,
		func() error {
			return ipc.Register(dispatcher, "diagnostics_stop", func(ctx context.Context, _ *ipc.Call, _ struct{}) (diagnosticsStatusDTO, error) {
				if err := s.authorize(ctx); err != nil {
					return diagnosticsStatusDTO{}, err
				}
				if session := diagcapture.Active(); session != nil {
					session.Stop()
				}
				return s.status()
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_save_archive", func(ctx context.Context, _ *ipc.Call, input diagnosticsSaveRequest) (any, error) {
				if err := s.authorize(ctx); err != nil {
					return nil, err
				}
				return nil, s.saveArchive(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_delete", func(ctx context.Context, _ *ipc.Call, input diagnosticsPathRequest) (diagnosticsStatusDTO, error) {
				if err := s.authorize(ctx); err != nil {
					return diagnosticsStatusDTO{}, err
				}
				if err := diagcapture.Delete(s.paths, input.Path, s.activeDir()); err != nil {
					if errors.Is(err, diagcapture.ErrCaptureActive) {
						return diagnosticsStatusDTO{}, ipc.WrapError(ipc.CodeBadParam, msg.T("This launch is being recorded and cannot be deleted"), err)
					}
					return diagnosticsStatusDTO{}, diagnosticsIPCError(err)
				}
				return s.status()
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_clear", func(ctx context.Context, _ *ipc.Call, _ struct{}) (diagnosticsStatusDTO, error) {
				if err := s.authorize(ctx); err != nil {
					return diagnosticsStatusDTO{}, err
				}
				if _, err := diagcapture.Clear(s.paths, s.activeDir()); err != nil {
					return diagnosticsStatusDTO{}, ipc.WrapError(ipc.CodeIO, msg.Sprintf("Some debug records could not be deleted: %s", err.Error()), err)
				}
				return s.status()
			})
		},
		func() error {
			return ipc.Register(dispatcher, "diagnostics_report_frontend", func(ctx context.Context, _ *ipc.Call, input diagnosticsFrontendReport) (any, error) {
				if err := s.authorize(ctx); err != nil {
					return nil, err
				}
				line, err := input.encode()
				if err != nil {
					return nil, err
				}
				if input.Kind == "start" {
					slog.Debug("page loaded", "navigation", oneOf(input.Navigation, "navigate", "reload", "back_forward", "prerender"), "previous_page", oneOf(input.PreviousPage, "none", "closed", "lost"))
				}
				if err := diagcapture.AppendFrontend(line); err != nil {
					switch {
					case errors.Is(err, diagcapture.ErrNoActiveCapture):
						return nil, ipc.WrapError(ipc.CodeBadParam, msg.T("There is no debug recording in progress"), err)
					case errors.Is(err, diagcapture.ErrFrontendFull):
						return nil, ipc.WrapError(ipc.CodeBadParam, msg.T("The frontend performance data has reached its limit"), err)
					}
					return nil, ipc.WrapError(ipc.CodeIO, msg.T("Unable to write frontend performance data"), err)
				}
				return nil, nil
			})
		},
	)
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}
