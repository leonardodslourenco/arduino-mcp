package arduino

import "time"

// VersionInfo represents parsed output from `arduino-cli version --json`.
type VersionInfo struct {
	Application   string `json:"application"`
	VersionString string `json:"version_string"`
	Commit        string `json:"commit,omitempty"`
	Status        string `json:"status,omitempty"`
	Date          string `json:"date,omitempty"`
}

// ConfigDumpResult represents key directories from `arduino-cli config dump --json`.
type ConfigDumpResult struct {
	DataDir      string `json:"data_dir"`
	DownloadsDir string `json:"downloads_dir,omitempty"`
	UserDir      string `json:"user_dir,omitempty"`
}

// InstalledCore represents an installed board platform from `arduino-cli core list --json`.
type InstalledCore struct {
	ID               string `json:"id"`
	Name             string `json:"name,omitempty"`
	InstalledVersion string `json:"installed_version"`
	LatestVersion    string `json:"latest_version,omitempty"`
	Maintainer       string `json:"maintainer,omitempty"`
}

// MatchingBoard represents a board identified on a detected serial port.
type MatchingBoard struct {
	Name string `json:"name"`
	FQBN string `json:"fqbn"`
}

// DetectedPort represents an entry from `arduino-cli board list --json`.
type DetectedPort struct {
	Address        string            `json:"address"`
	Label          string            `json:"label,omitempty"`
	Protocol       string            `json:"protocol,omitempty"`
	ProtocolLabel  string            `json:"protocol_label,omitempty"`
	HardwareID     string            `json:"hardware_id,omitempty"`
	Properties     map[string]string `json:"properties,omitempty"`
	MatchingBoards []MatchingBoard   `json:"matching_boards,omitempty"`
}

// CompileRequest configures a safe `arduino-cli compile --json` invocation.
type CompileRequest struct {
	SketchDir      string
	FQBN           string
	BuildPath      string
	ExportBinaries bool
	Warnings       string
	Clean          bool
	Timeout        time.Duration
}

// SectionSize represents one executable memory section reported by arduino-cli.
type SectionSize struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	MaxSize int64  `json:"max_size"`
}

// CompileResult captures parsed compilation results and diagnostics.
type CompileResult struct {
	Success         bool              `json:"success"`
	FQBN            string            `json:"fqbn"`
	SketchDir       string            `json:"sketch_dir"`
	BuildPath       string            `json:"build_path"`
	CompilerOut     string            `json:"compiler_out,omitempty"`
	CompilerErr     string            `json:"compiler_err,omitempty"`
	Sections        []SectionSize     `json:"sections,omitempty"`
	BuildProperties map[string]string `json:"build_properties,omitempty"`
	CompilerPath    string            `json:"compiler_path,omitempty"`
	Duration        time.Duration     `json:"duration"`
}

// UploadRequest configures a safe `arduino-cli upload --json` invocation.
type UploadRequest struct {
	SketchDir string
	FQBN      string
	Port      string
	InputDir  string
	Verify    bool
	Timeout   time.Duration
}

// UploadResult captures parsed firmware upload results and diagnostics.
type UploadResult struct {
	Success           bool          `json:"success"`
	FQBN              string        `json:"fqbn"`
	Port              string        `json:"port"`
	UpdatedUploadPort string        `json:"updated_upload_port,omitempty"`
	Stdout            string        `json:"stdout,omitempty"`
	Stderr            string        `json:"stderr,omitempty"`
	Duration          time.Duration `json:"duration"`
}
