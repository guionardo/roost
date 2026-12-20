package protocol

import "encoding/json"

// Envelope is the single frame shape on every WebSocket in the system.
type Envelope struct {
	Type string          `json:"type"`
	ID   string          `json:"id,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

const (
	TypeRegister          = "register"
	TypeHeartbeat         = "heartbeat"
	TypeMetrics           = "metrics"
	TypeProcesses         = "processes"
	TypeAck               = "ack"
	TypeError             = "error"
	TypeGetMetrics        = "get_metrics"
	TypeGetProcs          = "get_processes"
	TypeCheckUpdate       = "check_update"
	TypeUpdateStatus      = "update_status"
	TypeGetLogs           = "get_logs"
	TypeLogs              = "logs"
	TypeTermOpen          = "term_open"
	TypeTermReady         = "term_ready"
	TypeTermData          = "term_data"
	TypeTermResize        = "term_resize"
	TypeTermClose         = "term_close"
	TypeTermExit          = "term_exit"
	TypeFileList          = "file_list"
	TypeFileListResult    = "file_list_result"
	TypeFileStat          = "file_stat"
	TypeFileStatResult    = "file_stat_result"
	TypeFileDownloadStart = "file_download_start"
	TypeFileDownloadMeta  = "file_download_meta"
	TypeFileDownloadChunk = "file_download_chunk"
	TypeFileUploadStart   = "file_upload_start"
	TypeFileUploadChunk   = "file_upload_chunk"
	TypeFileUploadDone    = "file_upload_done"
	TypeFileUploadStaged  = "file_upload_staged"
	TypeFileCommit        = "file_commit"
	TypeFileAck           = "file_ack"
	TypeFileDone          = "file_done"
	TypeFileError         = "file_error"
	TypeFileCancel        = "file_cancel"
	TypeFileRootsGet      = "file_roots_get"
	TypeFileRootsSet      = "file_roots_set"
	TypeFileRootsResult   = "file_roots_result"
	TypeSetServerURL      = "set_server_url"
	TypeServerURLResult   = "server_url_result"
)

const (
	FileErrOutsideRoots = "outside_roots"
	FileErrNotFound     = "not_found"
	FileErrExists       = "exists"
	FileErrTooLarge     = "too_large"
	FileErrPermission   = "permission"
	FileErrInvalid      = "invalid"
	FileErrIO           = "io"
	FileErrCancelled    = "cancelled"
	FileErrBusy         = "busy"
)

type Register struct {
	MachineID  string `json:"machine_id"`
	Hostname   string `json:"hostname"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Version    string `json:"version"`
	HardwareID string `json:"hardware_id,omitempty"`
	ServerURL  string `json:"server_url,omitempty"`
}

type DiskUsage struct {
	Device string `json:"device"`
	Mount  string `json:"mount"`
	FSType string `json:"fstype,omitempty"`
	Used   uint64 `json:"used"`
	Free   uint64 `json:"free"`
	Total  uint64 `json:"total"`
}

type SmartDrive struct {
	Device             string   `json:"device"`
	Model              string   `json:"model,omitempty"`
	Health             string   `json:"health"`
	TemperatureC       *float64 `json:"temperature_c,omitempty"`
	WearPercent        *float64 `json:"wear_percent,omitempty"`
	ReallocatedSectors *uint64  `json:"reallocated_sectors,omitempty"`
	Error              string   `json:"error,omitempty"`
	Remedy             string   `json:"remedy,omitempty"`
}

type SmartReport struct {
	State     string       `json:"state"`
	Message   string       `json:"message,omitempty"`
	Remedy    string       `json:"remedy,omitempty"`
	CheckedAt int64        `json:"checked_at,omitempty"`
	Drives    []SmartDrive `json:"drives,omitempty"`
}

type Metrics struct {
	CPU                float64      `json:"cpu"`
	MemUsed            uint64       `json:"mem_used"`
	MemTotal           uint64       `json:"mem_total"`
	DiskUsed           uint64       `json:"disk_used"`
	DiskTotal          uint64       `json:"disk_total"`
	Disks              []DiskUsage  `json:"disks,omitempty"`
	Smart              *SmartReport `json:"smart,omitempty"`
	UptimeSeconds      uint64       `json:"uptime_seconds"`
	AgentUptimeSeconds uint64       `json:"agent_uptime_seconds"`
	IdleSeconds        float64      `json:"idle_seconds"`
	Foreground         string       `json:"foreground"`
	TS                 int64        `json:"ts"`
}

type Process struct {
	PID  int32   `json:"pid"`
	Name string  `json:"name"`
	CPU  float64 `json:"cpu"`
	Mem  float32 `json:"mem"`
	User string  `json:"user"`
}

type ProcessRequest struct {
	Query  string `json:"query,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type UpdateStatus struct {
	Status  string `json:"status"`
	Current string `json:"current,omitempty"`
	Target  string `json:"target,omitempty"`
	Error   string `json:"error,omitempty"`
}

// UpdateRecord is the last update status reported by an agent, persisted by the
// server so failures remain visible when the agent is offline.
type UpdateRecord struct {
	Status  string `json:"status"`
	Current string `json:"current,omitempty"`
	Target  string `json:"target,omitempty"`
	Error   string `json:"error,omitempty"`
	At      int64  `json:"at,omitempty"`
}

type LogRequest struct {
	MaxBytes int `json:"max_bytes,omitempty"`
}

type LogChunk struct {
	Content   string `json:"content"`
	Truncated bool   `json:"truncated"`
	Size      int64  `json:"size"`
	Error     string `json:"error,omitempty"`
}

// AgentManifest describes the agent assets the server can distribute.
type AgentAsset struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

type AgentManifest struct {
	Version           string                `json:"version"`
	Sequence          int64                 `json:"sequence,omitempty"`
	Assets            map[string]AgentAsset `json:"assets"`
	Signature         string                `json:"signature,omitempty"`
	SequenceSignature string                `json:"sequence_signature,omitempty"`
}

// SignedBytes returns the legacy payload (version + assets) covered by
// Signature. It deliberately excludes Sequence so agents predating sequence
// replay protection can still verify updates.
func (m AgentManifest) SignedBytes() ([]byte, error) {
	m.Signature = ""
	m.SequenceSignature = ""
	m.Sequence = 0
	return json.Marshal(m)
}

// SequenceBytes is the canonical payload covered by SequenceSignature.
func (m AgentManifest) SequenceBytes() ([]byte, error) {
	return json.Marshal(struct {
		Version  string `json:"version"`
		Sequence int64  `json:"sequence"`
	}{m.Version, m.Sequence})
}

// MachineView is a machine as shown to the dashboard: stored identity plus live
// state merged in by the server.
type MachineView struct {
	ID                  string        `json:"id"`
	Name                string        `json:"name"`
	Hostname            string        `json:"hostname"`
	OS                  string        `json:"os"`
	Arch                string        `json:"arch"`
	Version             string        `json:"version"`
	TerminalAllowed     bool          `json:"terminal_allowed"`
	TerminalBusy        bool          `json:"terminal_busy"`
	TerminalSessionID   string        `json:"terminal_session_id,omitempty"`
	FileTransferAllowed bool          `json:"file_transfer_allowed"`
	ServerURL           string        `json:"server_url,omitempty"`
	Online              bool          `json:"online"`
	LastSeen            int64         `json:"last_seen"`
	Metrics             *Metrics      `json:"metrics,omitempty"`
	Update              *UpdateRecord `json:"update,omitempty"`
	LatestVersion       string        `json:"latest_version,omitempty"`
	UpdateAvailable     bool          `json:"update_available,omitempty"`
}

type TermOpen struct {
	SessionID string `json:"session_id"`
	Cols      uint16 `json:"cols"`
	Rows      uint16 `json:"rows"`
}

type TermReady struct {
	SessionID    string `json:"session_id"`
	ResumeToken  string `json:"resume_token"`
	GraceSeconds int    `json:"grace_seconds"`
}

type TermData struct {
	SessionID string `json:"session_id"`
	Data      []byte `json:"data"`
	Offset    int64  `json:"offset,omitempty"`
}

type FileListRequest struct {
	Path string `json:"path,omitempty"`
}

type FileEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsDir     bool   `json:"is_dir,omitempty"`
	IsSymlink bool   `json:"is_symlink,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Modified  int64  `json:"modified,omitempty"`
}

type FileListResult struct {
	Path      string      `json:"path,omitempty"`
	Parent    string      `json:"parent,omitempty"`
	Separator string      `json:"separator"`
	Roots     []string    `json:"roots,omitempty"`
	Entries   []FileEntry `json:"entries,omitempty"`
	MaxBytes  int64       `json:"max_bytes,omitempty"`
	Code      string      `json:"code,omitempty"`
	Error     string      `json:"error,omitempty"`
}

type FileStatRequest struct {
	Path string `json:"path"`
}

type FileStatResult struct {
	Path      string `json:"path,omitempty"`
	Name      string `json:"name,omitempty"`
	IsDir     bool   `json:"is_dir,omitempty"`
	IsSymlink bool   `json:"is_symlink,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Modified  int64  `json:"modified,omitempty"`
	Code      string `json:"code,omitempty"`
	Error     string `json:"error,omitempty"`
}

type FileDownloadStart struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

type FileDownloadMeta struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified,omitempty"`
}

type FileDownloadChunk struct {
	ID   string `json:"id"`
	Seq  uint64 `json:"seq"`
	Data []byte `json:"data,omitempty"`
	EOF  bool   `json:"eof,omitempty"`
}

type FileUploadStart struct {
	ID        string `json:"id"`
	Dir       string `json:"dir"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

type FileUploadChunk struct {
	ID   string `json:"id"`
	Seq  uint64 `json:"seq"`
	Data []byte `json:"data"`
}

type FileUploadDone struct {
	ID   string `json:"id"`
	Size int64  `json:"size"`
}

type FileUploadStaged struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type FileCommit struct {
	ID string `json:"id"`
}

type FileAck struct {
	ID  string `json:"id"`
	Seq uint64 `json:"seq"`
}

type FileDone struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type FileError struct {
	ID      string `json:"id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type FileCancel struct {
	ID string `json:"id"`
}

type FileRootsSetRequest struct {
	Roots []string `json:"roots"`
}

type FileRootsResult struct {
	Persisted []string `json:"persisted,omitempty"`
	Static    []string `json:"static,omitempty"`
	Effective []string `json:"effective,omitempty"`
	MaxBytes  int64    `json:"max_bytes,omitempty"`
	Code      string   `json:"code,omitempty"`
	Error     string   `json:"error,omitempty"`
}

type SetServerURLRequest struct {
	URL string `json:"url"`
}

type ServerURLResult struct {
	URL      string `json:"url,omitempty"`
	Previous string `json:"previous,omitempty"`
	Code     string `json:"code,omitempty"`
	Error    string `json:"error,omitempty"`
}

type TermResize struct {
	SessionID string `json:"session_id"`
	Cols      uint16 `json:"cols"`
	Rows      uint16 `json:"rows"`
}

type TermExit struct {
	SessionID string `json:"session_id"`
	Code      int    `json:"code"`
	Error     string `json:"error,omitempty"`
}

func Marshal(typ, id string, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	out, err := json.Marshal(Envelope{Type: typ, ID: id, Data: b})
	if err != nil {
		return nil
	}
	return out
}

func MarshalRaw(typ, id string, data []byte) []byte {
	out, err := json.Marshal(Envelope{Type: typ, ID: id, Data: data})
	if err != nil {
		return nil
	}
	return out
}

func Decode(data []byte) (Envelope, error) {
	var e Envelope
	err := json.Unmarshal(data, &e)
	return e, err
}

func Into[T any](e Envelope, into *T) error {
	if len(e.Data) == 0 {
		return nil
	}
	return json.Unmarshal(e.Data, into)
}
