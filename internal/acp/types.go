package acp

import "encoding/json"

// ProtocolVersion is the ACP major version spoken.
const ProtocolVersion = 1

// Method names.
const (
	MInitialize        = "initialize"
	MAuthenticate      = "authenticate"
	MSessionNew        = "session/new"
	MSessionLoad       = "session/load"
	MSessionPrompt     = "session/prompt"
	MSessionCancel     = "session/cancel"
	MSessionSetMode    = "session/set_mode"
	MSessionSetConfig  = "session/set_config_option"
	MSessionSetModel   = "session/set_model" // unstable, opencode and others
	MSessionUpdate     = "session/update"
	MRequestPermission = "session/request_permission"
	MFSRead            = "fs/read_text_file"
	MFSWrite           = "fs/write_text_file"
	MTermCreate        = "terminal/create"
	MTermOutput        = "terminal/output"
	MTermWait          = "terminal/wait_for_exit"
	MTermKill          = "terminal/kill"
	MTermRelease       = "terminal/release"
)

// StopReason values of a prompt response.
const (
	StopEndTurn   = "end_turn"
	StopMaxTokens = "max_tokens"
	StopMaxTurns  = "max_turn_requests"
	StopRefusal   = "refusal"
	StopCancelled = "cancelled"
)

type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"` // grok rejects a clientInfo without it
}

type FSCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

type ClientCapabilities struct {
	FS       FSCapabilities `json:"fs"`
	Terminal bool           `json:"terminal"`
}

type InitializeRequest struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
	ClientInfo         *Implementation    `json:"clientInfo,omitempty"`
}

type PromptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

type AgentCapabilities struct {
	LoadSession        bool               `json:"loadSession"`
	PromptCapabilities PromptCapabilities `json:"promptCapabilities"`
	MCPCapabilities    struct {
		HTTP bool `json:"http"`
		SSE  bool `json:"sse"`
	} `json:"mcpCapabilities"`
	SessionCapabilities struct {
		AdditionalDirectories json.RawMessage `json:"additionalDirectories,omitempty"`
		Resume                json.RawMessage `json:"resume,omitempty"`
		List                  json.RawMessage `json:"list,omitempty"`
	} `json:"sessionCapabilities"`
}

type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"`
}

type InitializeResponse struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
	AgentInfo         *Implementation   `json:"agentInfo,omitempty"`
}

type EnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// McpServer is an MCP server of session/new. The stdio variant (the baseline
// every agent supports) has no "type" discriminator; "http" and "sse" carry a
// URL and header list and may only be sent when the agent's
// mcpCapabilities allow them.
type McpServer struct {
	Type    string // "" (stdio), "http" or "sse"
	Name    string
	Command string
	Args    []string
	Env     []EnvVariable
	URL     string
	Headers []EnvVariable
}

// MarshalJSON emits the ACP wire shape of the variant.
func (m McpServer) MarshalJSON() ([]byte, error) {
	if m.Type == "http" || m.Type == "sse" {
		h := m.Headers
		if h == nil {
			h = []EnvVariable{}
		}
		return json.Marshal(struct {
			Type    string        `json:"type"`
			Name    string        `json:"name"`
			URL     string        `json:"url"`
			Headers []EnvVariable `json:"headers"`
		}{m.Type, m.Name, m.URL, h})
	}
	args, env := m.Args, m.Env
	if args == nil {
		args = []string{}
	}
	if env == nil {
		env = []EnvVariable{}
	}
	return json.Marshal(struct {
		Name    string        `json:"name"`
		Command string        `json:"command"`
		Args    []string      `json:"args"`
		Env     []EnvVariable `json:"env"`
	}{m.Name, m.Command, args, env})
}

type NewSessionRequest struct {
	Cwd                   string      `json:"cwd"`
	AdditionalDirectories []string    `json:"additionalDirectories,omitempty"`
	McpServers            []McpServer `json:"mcpServers"`
}

type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type SessionModeState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []SessionMode `json:"availableModes"`
}

// ModelState is the unstable "models" block of session/new (opencode, grok).
type ModelState struct {
	CurrentModelID  string      `json:"currentModelId"`
	AvailableModels []ModelInfo `json:"availableModels"`
}

type ModelInfo struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigOption is a session configuration selector (category "model",
// "mode", "thought_level", ...).
type ConfigOption struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Category     string          `json:"category,omitempty"`
	Type         string          `json:"type"`
	CurrentValue json.RawMessage `json:"currentValue,omitempty"`
	Options      json.RawMessage `json:"options,omitempty"` // flat or grouped select options
}

// SelectOption is one value of a select ConfigOption (flattened from groups).
type SelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Values flattens a select option's choices.
func (o ConfigOption) Values() []SelectOption {
	var flat []SelectOption
	if json.Unmarshal(o.Options, &flat) == nil && (len(flat) == 0 || flat[0].Value != "") {
		return flat
	}
	var groups []struct {
		Options []SelectOption `json:"options"`
	}
	var out []SelectOption
	if json.Unmarshal(o.Options, &groups) == nil {
		for _, g := range groups {
			out = append(out, g.Options...)
		}
	}
	return out
}

// Current is the current value as a string ("" for non-strings).
func (o ConfigOption) Current() string {
	var s string
	_ = json.Unmarshal(o.CurrentValue, &s)
	return s
}

type SessionSetup struct {
	SessionID     string            `json:"sessionId"`
	Modes         *SessionModeState `json:"modes,omitempty"`
	Models        *ModelState       `json:"models,omitempty"`
	ConfigOptions []ConfigOption    `json:"configOptions,omitempty"`
}

type LoadSessionRequest struct {
	SessionID             string      `json:"sessionId"`
	Cwd                   string      `json:"cwd"`
	AdditionalDirectories []string    `json:"additionalDirectories,omitempty"`
	McpServers            []McpServer `json:"mcpServers"`
}

// ContentBlock is a text, image, resource_link or resource block.
type ContentBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Data     string          `json:"data,omitempty"`
	MimeType string          `json:"mimeType,omitempty"`
	URI      string          `json:"uri,omitempty"`
	Name     string          `json:"name,omitempty"`
	Title    string          `json:"title,omitempty"`
	Resource json.RawMessage `json:"resource,omitempty"`
}

type PromptRequest struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type PromptResponse struct {
	StopReason string          `json:"stopReason"`
	Usage      json.RawMessage `json:"usage,omitempty"` // unstable per-turn token usage
}

type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // allow_once | allow_always | reject_once | reject_always
}

type RequestPermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  json.RawMessage    `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

type RequestPermissionResponse struct {
	Outcome struct {
		Outcome  string `json:"outcome"` // selected | cancelled
		OptionID string `json:"optionId,omitempty"`
	} `json:"outcome"`
}

type ReadTextFileRequest struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Line      int    `json:"line,omitempty"`  // 1-based
	Limit     int    `json:"limit,omitempty"` // lines
}

type WriteTextFileRequest struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}

type CreateTerminalRequest struct {
	SessionID       string        `json:"sessionId"`
	Command         string        `json:"command"`
	Args            []string      `json:"args,omitempty"`
	Env             []EnvVariable `json:"env,omitempty"`
	Cwd             string        `json:"cwd,omitempty"`
	OutputByteLimit int           `json:"outputByteLimit,omitempty"`
}

type TerminalRef struct {
	SessionID  string `json:"sessionId"`
	TerminalID string `json:"terminalId"`
}

type ExitStatus struct {
	ExitCode *int    `json:"exitCode"`
	Signal   *string `json:"signal"`
}

type TerminalOutputResponse struct {
	Output     string      `json:"output"`
	Truncated  bool        `json:"truncated"`
	ExitStatus *ExitStatus `json:"exitStatus"`
}

// Command is an entry of available_commands_update (slash commands).
type Command struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Hint        string `json:"hint,omitempty"` // input hint, when the command takes an argument
}
