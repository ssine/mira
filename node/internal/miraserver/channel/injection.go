package channel

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ssine/mira/node/internal/miraserver/nodes"
)

const (
	miraCLIInstructionsBegin       = "MIRA_CLI_INSTRUCTIONS_V1_BEGIN"
	miraCLIInstructionsEnd         = "MIRA_CLI_INSTRUCTIONS_V1_END"
	nodeDeveloperInstructionsBegin = "MIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_BEGIN"
	nodeDeveloperInstructionsEnd   = "MIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_END"
)

var (
	bundledCodexPathPattern = regexp.MustCompile(`(?i)^(.*[\\/])mira-codex-package[\\/]bin[\\/]codex(?:\.exe)?$`)
	miraInstructionsPattern = regexp.MustCompile(`(?s)\n?MIRA_CLI_INSTRUCTIONS_V1_BEGIN.*?MIRA_CLI_INSTRUCTIONS_V1_END\n?`)
	nodeInstructionsPattern = regexp.MustCompile(`(?s)\n?MIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_BEGIN.*?MIRA_NODE_DEVELOPER_INSTRUCTIONS_V1_END\n?`)
)

func ProtocolToken(request *http.Request) (string, bool) {
	if request.URL.Query().Get("transport") == "https" {
		if value, ok := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer "); ok && value != "" {
			return value, true
		}
	}
	for _, protocol := range websocketProtocols(request) {
		if !strings.HasPrefix(protocol, "auth.") {
			continue
		}
		encoded := strings.TrimPrefix(protocol, "auth.")
		if encoded == "" {
			return "", false
		}
		decoded, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil || !utf8.Valid(decoded) {
			return "", false
		}
		return string(decoded), true
	}
	return "", false
}

func websocketProtocols(request *http.Request) []string {
	var result []string
	for _, header := range request.Header.Values("Sec-WebSocket-Protocol") {
		for _, value := range strings.Split(header, ",") {
			if value = strings.TrimSpace(value); value != "" {
				result = append(result, value)
			}
		}
	}
	return result
}

func hasWebSocketProtocol(request *http.Request, expected string) bool {
	if request.URL.Query().Get("transport") == "https" {
		return request.Header.Get("X-Mira-Protocol") == expected
	}
	for _, protocol := range websocketProtocols(request) {
		if protocol == expected {
			return true
		}
	}
	return false
}

func validNativeAbsolutePath(value, platform string) bool {
	if value == "" || len(utf16.Encode([]rune(value))) > 4096 {
		return false
	}
	for _, character := range value {
		if character <= 0x1f || character == 0x7f {
			return false
		}
	}
	if platform == "windows" {
		if strings.HasPrefix(value, `\\`) {
			return true
		}
		return len(value) >= 3 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) &&
			value[1] == ':' && (value[2] == '/' || value[2] == '\\')
	}
	return strings.HasPrefix(value, "/")
}

func targetMiraCLIPath(target *nodes.Node) string {
	if target == nil {
		return ""
	}
	candidates := []any{target.ReportedAppServer["miraCliPath"], target.MachineStatus["miraCliPath"]}
	if codexPath, ok := target.ReportedAppServer["codexPath"].(string); ok {
		if match := bundledCodexPathPattern.FindStringSubmatch(codexPath); match != nil {
			name := "mira"
			if target.Platform == "windows" {
				name = "mira.exe"
			}
			candidates = append(candidates, match[1]+name)
		}
	}
	for _, candidate := range candidates {
		if path, ok := candidate.(string); ok && validNativeAbsolutePath(path, target.Platform) {
			return path
		}
	}
	return ""
}

func targetDefaultCWD(target *nodes.Node) string {
	if target == nil {
		return ""
	}
	value, _ := target.DesiredAppServer["defaultCwd"].(string)
	if validNativeAbsolutePath(value, target.Platform) {
		return value
	}
	return ""
}

func targetDeveloperInstructionsFile(target *nodes.Node) (string, error) {
	if target == nil {
		return "", nil
	}
	value := target.DesiredAppServer["developerInstructionsFile"]
	if value == nil || value == "" {
		return "", nil
	}
	path, ok := value.(string)
	if ok && validNativeAbsolutePath(path, target.Platform) {
		return path, nil
	}
	return "", channelError("the configured Node Developer instructions file is not a valid native absolute path", 500, "invalid_developer_instructions_file")
}

func shellInvocation(path, platform string) string {
	if platform == "windows" {
		return "& '" + strings.ReplaceAll(path, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(path, "'", `'"'"'`) + "'"
}

func miraCLIInstructions(target *nodes.Node) string {
	path := targetMiraCLIPath(target)
	if path == "" {
		return ""
	}
	executable := shellInvocation(path, target.Platform)
	return strings.Join([]string{
		miraCLIInstructionsBegin,
		"Use the Mira CLI to inspect and operate other authorized Mira Nodes and Mira Server resources from this execution Node.",
		"The Mira CLI absolute path is " + jsQuote(path) + ". Invoke that exact path as a normal shell command (for example: " + executable + " <command> ...); do not assume mira is on PATH.",
		"Run " + executable + " <command> --help before using an unfamiliar command or flag. Use selectors (Node ID, exact nodeKey, or exact alias) returned by nodes list; never guess selectors, and never read or expose the Mira identity credential.",
		"Commands:",
		"- nodes: discover trusted Nodes and capabilities (" + executable + " nodes list --summary [--online] [--capability files|process|pty|screen|ssh] --json; nodes get --node <selector> --json).",
		"- file: remote roots/stat/list/read/write/mkdir/move/remove inside allowed roots; --output downloads and --input/--stdin uploads stream automatically without a total size limit; Windows defaults to --execution-context user (pass system only when LocalSystem is required; --user-session-id selects a session).",
		"- process: remote count/list/run/start/poll/signal (process run waits and streams output; start/poll/signal manage background jobs; Windows supports --execution-context and --user-session-id).",
		"- pty: remote interactive terminals (list/open/poll/write/resize/close; pty write supports --stdin for multi-line or special input).",
		"- screen: inspect and control Android displays (display/hierarchy/screenshot/tap/swipe/key/text). Prefer hierarchy when text layout suffices; screenshot saves PNG to --output or an auto-cleaned temp file and prints localPath (open localPath with your file/image viewer); tap/swipe/key/text support --screenshot [--after-ms MS]; text supports --stdin.",
		"- ssh / scp / sftp: native remote shell and file copy (" + executable + " ssh <node> -- <cmd>; scp <local> <node>::<abs-path>; scp -rp <dir> <node>::<abs-dir>; sftp -b <batch> <node>).",
		"- site: manage persistent public HTTP sites proxying to a Node loopback port (list/get/create/update/delete; upstream app owns authentication).",
		"- bot: manage Bots, conversations, views, automations, items and the decision inbox (" + executable + " bot --help). Ordinary conversations can also use bot item and bot ask.",
		"- schedule / notify: manage scheduled scripts on Nodes, or send alerts to Android devices.",
		"- conversation send <uuid> --stdin queues a new turn. Add --steer to correct a running turn now. Check turnId for acceptance. Use --notify-on-complete to wake on completion or conversation wait <request-id> to collect the result.",
		"- conversation wake: schedule a follow-up in this same conversation (--after 4h or --at RFC3339, --every 6h for repeats, optional --message TEXT). Use --list before scheduling, or --pause/--resume/--now/--cancel ID. Scheduling persists on Mira Server. A timer is not new user authorization.",
		"- conversation: search and read Mira conversations across Codex, Claude and Antigravity without querying databases (" + executable + " conversation search <terms...> [--any] [--engine codex|claude|antigravity] [--since YYYY-MM-DD] [--json]; conversation read <uuid> [--tail N] [--kind user,assistant,tool] [--tool-output-limit BYTES] [--no-tools] [--json]).",
		miraCLIInstructionsEnd,
	}, "\n")
}

func mergeDeveloperInstructions(existing any, additions ...string) (string, bool) {
	current, _ := existing.(string)
	current = strings.TrimSpace(nodeInstructionsPattern.ReplaceAllString(miraInstructionsPattern.ReplaceAllString(current, "\n"), "\n"))
	sections := make([]string, 0, 1+len(additions))
	if current != "" {
		sections = append(sections, current)
	}
	for _, addition := range additions {
		if addition != "" {
			sections = append(sections, addition)
		}
	}
	if len(sections) == 0 {
		return "", false
	}
	return strings.Join(sections, "\n\n"), true
}

func safeStoreID(value string, supplied bool) (string, bool) {
	if !supplied {
		return "personal", true
	}
	if len(value) < 1 || len(value) > 128 {
		return "", false
	}
	for _, character := range value {
		if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("._-", character)) {
			return "", false
		}
	}
	return value, true
}

func canonicalJSON(value any) (string, error) {
	var output bytes.Buffer
	if err := writeCanonicalJSON(&output, value); err != nil {
		return "", err
	}
	return output.String(), nil
}

func requestDigest(value any) (string, error) {
	canonical, err := canonicalJSON(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(digest[:]), nil
}

func writeCanonicalJSON(output *bytes.Buffer, value any) error {
	switch typed := value.(type) {
	case nil:
		output.WriteString("null")
	case bool:
		if typed {
			output.WriteString("true")
		} else {
			output.WriteString("false")
		}
	case string:
		output.WriteString(jsQuote(typed))
	case json.Number:
		number, err := strconv.ParseFloat(string(typed), 64)
		if err != nil {
			return err
		}
		return writeCanonicalJSON(output, number)
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			output.WriteString("null")
			return nil
		}
		if typed == 0 {
			output.WriteByte('0')
			return nil
		}
		encoded, _ := json.Marshal(typed)
		output.Write(encoded)
	case int:
		output.WriteString(strconv.Itoa(typed))
	case int64:
		output.WriteString(strconv.FormatInt(typed, 10))
	case []any:
		output.WriteByte('[')
		for index, item := range typed {
			if index > 0 {
				output.WriteByte(',')
			}
			if err := writeCanonicalJSON(output, item); err != nil {
				return err
			}
		}
		output.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(left, right int) bool { return compareUTF16(keys[left], keys[right]) < 0 })
		output.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				output.WriteByte(',')
			}
			output.WriteString(jsQuote(key))
			output.WriteByte(':')
			if err := writeCanonicalJSON(output, typed[key]); err != nil {
				return err
			}
		}
		output.WriteByte('}')
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("canonical JSON: %w", err)
		}
		var decoded any
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			return err
		}
		return writeCanonicalJSON(output, decoded)
	}
	return nil
}

func compareUTF16(left, right string) int {
	a := utf16.Encode([]rune(left))
	b := utf16.Encode([]rune(right))
	for index := 0; index < len(a) && index < len(b); index++ {
		if a[index] < b[index] {
			return -1
		}
		if a[index] > b[index] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func jsQuote(value string) string {
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	quoted := strings.TrimSuffix(output.String(), "\n")
	quoted = strings.ReplaceAll(quoted, `\u2028`, "\u2028")
	quoted = strings.ReplaceAll(quoted, `\u2029`, "\u2029")
	return quoted
}
