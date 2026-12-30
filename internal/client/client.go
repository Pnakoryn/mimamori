// SPDX-License-Identifier: GPL-3.0-or-later

// Package client defines the download-client abstraction used by the
// dispatcher, its capabilities and registry, plus the path mapping shared by
// implementations. clienttest is the contract suite every client must pass;
// docs/adr/0002-provider-adapters.md explains the model.
package client

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

// APIVersion is the version of the DownloadClient interface. It changes when a method (or
// the meaning of an AddRequest or Torrent field) changes incompatibly; additions that
// adapters may ignore (a new optional interface, a new capability) keep it.
const APIVersion = 1

// Tag is put on every torrent we add; SeriesTag adds the per-series tag.
const Tag = "mimamori"

// PendingTag marks a torrent whose files are being selected (FileSelector). It carries no
// other tag of ours until it was started, so a torrent left behind by a crash is recognised.
const PendingTag = Tag + "-pending"

// SeriesTag returns the per-series tag, "mimamori-<anilistId>".
func SeriesTag(anilistID int64) string {
	return Tag + "-" + strconv.FormatInt(anilistID, 10)
}

// State is our own, client-independent torrent state.
type State string

// Torrent states.
const (
	StateQueued      State = "queued"
	StateDownloading State = "downloading"
	StateCompleted   State = "completed"
	StateStalled     State = "stalled"
	StateFailed      State = "failed"
)

// ErrNotStopped means a torrent added with AddRequest.Paused could not be verified stopped:
// the client lists it in a state that may transfer. The caller must remove it.
var ErrNotStopped = errors.New("the torrent was not stopped")

// ErrNotConfigured is matched by the error of every adapter that has no connection settings
// yet (no URL), so a caller can tell "set one up" from a client that failed.
var ErrNotConfigured = errors.New("no download client is configured")

type notConfigured struct{ msg string }

func (e *notConfigured) Error() string        { return e.msg }
func (e *notConfigured) Is(target error) bool { return target == ErrNotConfigured }

// NotConfigured returns an error with the message msg that matches ErrNotConfigured.
func NotConfigured(msg string) error { return &notConfigured{msg} }

// AddRequest describes a torrent to add. Set URL (http .torrent link), Magnet or
// TorrentFile. SavePath is a local path; the client translates it. DownloadDir, when set, is
// where the client keeps the incomplete download before moving it to SavePath itself; only
// clients implementing IncompleteDirClient get it.
type AddRequest struct {
	URL         string
	Magnet      string
	SavePath    string
	DownloadDir string
	Category    string // overrides the client's default category when set
	Tags        []string
	// TorrentFile is the content of the .torrent file; when set it is uploaded instead of a
	// link.
	TorrentFile []byte
	// InfoHash is the release's hex info hash. A Paused add checks the torrent against it.
	InfoHash string
	// Paused adds the torrent stopped. Add returns only once the client lists the torrent
	// stopped, and an error wrapping ErrNotStopped when it can't verify that within its
	// timeout. The torrent may then be listed (and running), so the caller removes it.
	Paused bool
}

// Torrent is a torrent known to the client. SavePath is a local path.
type Torrent struct {
	Hash     string
	Name     string
	State    State
	Progress float64 // 0..1
	SavePath string
	Seeds    int
	ETA      time.Duration // zero when unknown
	Tags     []string
	// Category is the client's category of the torrent (empty when it has none).
	Category string
	// Stopped is set while the torrent is paused (stopped in qBittorrent 5): it neither
	// downloads nor uploads.
	Stopped bool
	// Downloaded is the number of payload bytes the client has downloaded for the torrent.
	Downloaded int64
	// ClientState is the client's own name of the state (e.g. qBittorrent's "stoppedDL"),
	// for reports.
	ClientState string
	// Error is the client's reason for StateFailed, when it gives one.
	Error string
	// ContentPath is the absolute local path of the torrent's content: the single file, or
	// the root folder; for a multi-file torrent without a root folder, the save path. Empty
	// when the client does not report it (see Content).
	ContentPath string
}

// ClientStateRefused is the ClientState of a torrent the built-in client refused (one of its
// files already exists and is not its own): an entry with an error, no torrent behind it.
const ClientStateRefused = "refused"

// Refused reports whether the client lists only a refusal for the torrent: it holds no data and
// no progress, and adding the torrent again is a new try.
func (t Torrent) Refused() bool {
	return t.State == StateFailed && t.ClientState == ClientStateRefused
}

// inTheWay ends the reason of a refusal over an existing file (InTheWayError).
const inTheWay = " already exists; the torrent would write over it"

// InTheWayError is the built-in client's refusal of a torrent one of whose files already exists
// and is not its own: nothing is written over Path. Its text is the refusal's Torrent.Error,
// which the tracker stores as the download's error (FileInTheWay reads it back).
type InTheWayError struct{ Path string }

func (e *InTheWayError) Error() string { return e.Path + inTheWay }

// FileInTheWay is the file a refusal reason (an InTheWayError's text: Torrent.Error, a
// download's stored error) names; "" for any other reason.
func FileInTheWay(reason string) string {
	path, ok := strings.CutSuffix(reason, inTheWay)
	if !ok || !filepath.IsAbs(path) {
		return ""
	}
	return path
}

// Content returns where the torrent's files are: ContentPath when set, else SavePath/Name.
func (t Torrent) Content() string {
	if t.ContentPath != "" {
		return filepath.Clean(t.ContentPath)
	}
	return filepath.Join(filepath.Clean(t.SavePath), t.Name)
}

// ContentIsSavePath reports whether the torrent has no root folder of its own: its files sit
// directly in the save path, so a path inside Content is not necessarily the torrent's.
func (t Torrent) ContentIsSavePath() bool {
	return t.ContentPath != "" && t.SavePath != "" && filepath.Clean(t.ContentPath) == filepath.Clean(t.SavePath)
}

// DownloadClient is a torrent client we can hand releases to.
//
// The contract (checked by clienttest):
//   - Add accepts what the Capabilities say (magnet, .torrent link, .torrent file), with a
//     local SavePath that the client translates (PathMap), the tags and the category. Once
//     Add returns, List shows the torrent.
//   - A Paused add returns only when the torrent is listed stopped, else an error wrapping
//     ErrNotStopped (StoppedAdd capability; clients without it refuse Paused adds).
//   - List returns the torrents carrying the tag (all with ""), hashes lower-case hex,
//     SavePath translated back to a local path, State one of ours, Progress within 0..1.
//   - Remove deletes the torrent (and its data with deleteFiles); removing a torrent the
//     client does not have is not an error.
//   - Rejected credentials are an error matching provider.ErrUnauthorized; a cancelled ctx
//     ends a call with an error; errors and the formatted client never contain a credential.
//   - The client is safe for concurrent use.
type DownloadClient interface {
	// Add queues a torrent.
	Add(ctx context.Context, req AddRequest) error
	// List returns the torrents carrying tag (all torrents when empty).
	List(ctx context.Context, tag string) ([]Torrent, error)
	// Remove deletes a torrent, and its files when deleteFiles is set.
	Remove(ctx context.Context, hash string, deleteFiles bool) error
}

// Capabilities says what a download client supports.
type Capabilities struct {
	// Magnet, TorrentURL and TorrentFile: the ways AddRequest can name the torrent.
	Magnet      bool `json:"magnet"`
	TorrentURL  bool `json:"torrent_url"`
	TorrentFile bool `json:"torrent_file"`
	// Tags: AddRequest.Tags are stored and List filters by tag. The dispatcher relies on
	// tags to find its own torrents, so a client without them needs another way (a label
	// or a name prefix) to emulate them.
	Tags bool `json:"tags"`
	// Category: AddRequest.Category is applied and listed.
	Category bool `json:"category"`
	// StoppedAdd: Paused adds are verified stopped (the canary relies on it).
	StoppedAdd bool `json:"stopped_add"`
	// IncompleteDir: the client keeps incomplete downloads in AddRequest.DownloadDir and
	// moves them itself (IncompleteDirClient).
	IncompleteDir bool `json:"incomplete_dir"`
	// SpeedLimits: per-torrent speed limits (no AddRequest field yet).
	SpeedLimits bool `json:"speed_limits"`
	// FileSelection: single files of a torrent can be left out (FileSelector).
	FileSelection bool `json:"file_selection"`
}

// Capable is implemented by every registered client (the contract suite requires it). It
// stays optional so that test fakes need not declare capabilities.
type Capable interface {
	Capabilities() Capabilities
}

// CapabilitiesOf returns the client's capabilities, and false when it declares none.
func CapabilitiesOf(c DownloadClient) (Capabilities, bool) {
	if cc, ok := c.(Capable); ok {
		return cc.Capabilities(), true
	}
	return Capabilities{}, false
}

// Registry holds the download-client adapters.
type Registry = provider.Registry[DownloadClient]

// Adapter is a registered download-client adapter.
type Adapter = provider.Adapter[DownloadClient]

// NewRegistry returns an empty download-client registry.
func NewRegistry() *Registry {
	return provider.NewRegistry[DownloadClient](provider.KindClient, APIVersion)
}

// IncompleteDirClient is implemented by clients that download into AddRequest.DownloadDir
// and move the finished files to AddRequest.SavePath themselves (qBittorrent's
// downloadPath). For other clients the dispatcher downloads into the download dir directly
// and copies the files into the series folder after completion.
type IncompleteDirClient interface {
	SupportsIncompleteDir() bool
}

// FileMover is implemented by clients that can move a torrent's files while it seeds
// (qBittorrent): the library layout moves held files through it, so seeding goes
// on from the new place.
type FileMover interface {
	// SetLocation moves the torrent's content to dir (a local path; the client
	// translates it) and makes dir its save path.
	SetLocation(ctx context.Context, hash, dir string) error
	// RenameFile renames one file of the torrent. oldPath and newPath are relative to the
	// torrent's save path, slash-separated.
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
	// Files lists the torrent's files, relative to its save path, slash-separated.
	Files(ctx context.Context, hash string) ([]string, error)
}

// File is one file of a torrent in the client.
type File struct {
	// Index is the client's own number of the file, for SelectFiles.
	Index int
	// Path is relative to the torrent's save path, slash-separated.
	Path string
	// Selected is false for a file the client leaves out.
	Selected bool
	Progress float64 // 0..1
}

// FileSelector is implemented by clients that can download only some files of a torrent
// (Capabilities.FileSelection; use SelectorOf). The torrent is added Paused with PendingTag,
// its files are selected, and only then it is started and gets its real tags.
type FileSelector interface {
	// FileList lists the torrent's files.
	FileList(ctx context.Context, hash string) ([]File, error)
	// SelectFiles selects the files on and leaves out the files off, by File.Index. It returns
	// only once the client lists them so, and no longer reports the torrent complete when a
	// newly selected file is not.
	SelectFiles(ctx context.Context, hash string, on, off []int) error
	// Start starts a stopped torrent; a running one stays as it is.
	Start(ctx context.Context, hash string) error
	// Retag adds and removes tags of the torrent.
	Retag(ctx context.Context, hash string, add, remove []string) error
}

// SelectorOf returns c's FileSelector when it declares the capability.
func SelectorOf(c DownloadClient) (FileSelector, bool) {
	caps, _ := CapabilitiesOf(c)
	s, ok := c.(FileSelector)
	return s, ok && caps.FileSelection
}

// ErrNotSelected means the client accepted a file selection (FileSelector.SelectFiles) but did
// not apply it.
var ErrNotSelected = errors.New("the file selection did not take effect")

// Provider hands out the download client to use now. A client whose connection settings
// can change while the service runs implements it; the orchestrator takes one client per
// run from it, so a run never switches clients halfway.
type Provider interface {
	Current(ctx context.Context) (DownloadClient, error)
}

// Service is implemented by a client that runs inside this process (the embedded engine).
// serve starts it at startup, so that its torrents resume at once, and closes it on
// shutdown; a command that ends sooner closes it before it exits.
type Service interface {
	Start(ctx context.Context) error
	Close() error
}

// ProbeStatus is the outcome of one Probe.
type ProbeStatus string

// Probe outcomes.
const (
	ProbePass ProbeStatus = "pass"
	ProbeWarn ProbeStatus = "warn"
	ProbeFail ProbeStatus = "fail"
)

// Probe is one finding of a client's self-test: what doctor shows as a step.
type Probe struct {
	Name   string
	Status ProbeStatus
	Detail string
	// Hint says how to fix a warning or failure.
	Hint string
}

// Prober is implemented by clients without a remote end to log in to (the embedded engine):
// doctor runs their probes instead of a login test.
type Prober interface {
	Probes(ctx context.Context) []Probe
}
