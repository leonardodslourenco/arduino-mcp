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

// BoardListAllRequest configures `arduino-cli board listall --json`.
type BoardListAllRequest struct {
	Query      string
	ShowHidden bool
}

// BoardSummary is a compact representation of an entry from `arduino-cli board listall --json`.
type BoardSummary struct {
	Name            string `json:"name"`
	FQBN            string `json:"fqbn"`
	PlatformID      string `json:"platform_id,omitempty"`
	PlatformName    string `json:"platform_name,omitempty"`
	PlatformVersion string `json:"platform_version,omitempty"`
	Maintainer      string `json:"maintainer,omitempty"`
	Hidden          bool   `json:"hidden,omitempty"`
}

// BoardConfigOptionValue represents one selectable value for a board config option.
type BoardConfigOptionValue struct {
	Value      string `json:"value"`
	ValueLabel string `json:"value_label,omitempty"`
	Selected   bool   `json:"selected,omitempty"`
}

// BoardConfigOption represents a board menu option from `arduino-cli board details --json`.
type BoardConfigOption struct {
	Option      string                   `json:"option"`
	OptionLabel string                   `json:"option_label,omitempty"`
	Values      []BoardConfigOptionValue `json:"values,omitempty"`
}

// BoardProgrammer represents a supported hardware programmer from `arduino-cli board details --json`.
type BoardProgrammer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform,omitempty"`
}

// BoardDetails is a compact summary of `arduino-cli board details --json`, omitting
// noisy build_properties and tools_dependencies payloads.
type BoardDetails struct {
	FQBN              string              `json:"fqbn"`
	Name              string              `json:"name"`
	Version           string              `json:"version,omitempty"`
	PropertiesID      string              `json:"properties_id,omitempty"`
	Official          bool                `json:"official,omitempty"`
	PackageName       string              `json:"package_name,omitempty"`
	PackageMaintainer string              `json:"package_maintainer,omitempty"`
	PlatformArch      string              `json:"platform_arch,omitempty"`
	PlatformName      string              `json:"platform_name,omitempty"`
	ConfigOptions     []BoardConfigOption `json:"config_options,omitempty"`
	Programmers       []BoardProgrammer   `json:"programmers,omitempty"`
}

// CoreInstallRequest configures a guarded `arduino-cli core install --json` invocation.
type CoreInstallRequest struct {
	CoreSpec    string
	UpdateIndex bool
	Timeout     time.Duration
}

// CoreInstallResult summarizes a completed `arduino-cli core install` operation.
type CoreInstallResult struct {
	CoreSpec     string        `json:"core_spec"`
	UpdatedIndex bool          `json:"updated_index"`
	Output       string        `json:"output,omitempty"`
	Stderr       string        `json:"stderr,omitempty"`
	Duration     time.Duration `json:"duration"`
}

// LibListRequest configures `arduino-cli lib list --json`.
type LibListRequest struct {
	All       bool
	Updatable bool
	FQBN      string
}

// InstalledLibrary represents one installed library from `arduino-cli lib list --json`.
type InstalledLibrary struct {
	Name              string   `json:"name"`
	Version           string   `json:"version,omitempty"`
	Author            string   `json:"author,omitempty"`
	Maintainer        string   `json:"maintainer,omitempty"`
	Sentence          string   `json:"sentence,omitempty"`
	Category          string   `json:"category,omitempty"`
	Architectures     []string `json:"architectures,omitempty"`
	Location          string   `json:"location,omitempty"`
	InstallDir        string   `json:"install_dir,omitempty"`
	ContainerPlatform string   `json:"container_platform,omitempty"`
}

// LibSearchRequest configures `arduino-cli lib search --json --omit-releases-details`.
type LibSearchRequest struct {
	Query   string
	Limit   int
	Timeout time.Duration
}

// LibrarySearchHit is a compact summary of one matching library from the Arduino Library Index.
type LibrarySearchHit struct {
	Name                   string   `json:"name"`
	LatestVersion          string   `json:"latest_version,omitempty"`
	Author                 string   `json:"author,omitempty"`
	Maintainer             string   `json:"maintainer,omitempty"`
	Sentence               string   `json:"sentence,omitempty"`
	Category               string   `json:"category,omitempty"`
	Architectures          []string `json:"architectures,omitempty"`
	Website                string   `json:"website,omitempty"`
	License                string   `json:"license,omitempty"`
	AvailableVersionsCount int      `json:"available_versions_count"`
}

// LibSearchResult holds bounded library search results from `arduino-cli lib search --json`.
type LibSearchResult struct {
	Query        string             `json:"query"`
	TotalMatches int                `json:"total_matches"`
	Returned     int                `json:"returned"`
	Truncated    bool               `json:"truncated"`
	Libraries    []LibrarySearchHit `json:"libraries"`
}

// LibInstallRequest configures a guarded `arduino-cli lib install --json` invocation.
type LibInstallRequest struct {
	LibrarySpec string
	UpdateIndex bool
	NoDeps      bool
	Timeout     time.Duration
}

// LibInstallResult summarizes a completed `arduino-cli lib install` operation.
type LibInstallResult struct {
	LibrarySpec  string        `json:"library_spec"`
	UpdatedIndex bool          `json:"updated_index"`
	NoDeps       bool          `json:"no_deps"`
	Output       string        `json:"output,omitempty"`
	Stderr       string        `json:"stderr,omitempty"`
	Duration     time.Duration `json:"duration"`
}
