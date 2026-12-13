package protocol

import (
	"encoding/json"
	"strings"
)

// InspectRequestSignals extracts lightweight routing signals (media presence,
// approximate character length, background-request markers) without storing body.
type RequestSignals struct {
	HasImage          bool
	HasVideo          bool
	HasTools          bool
	IsCompaction      bool
	SubagentMode      string
	MessageCount      int
	ApproxInputTokens int
	SystemPreview     string
	LastUserPreview   string
}

func isEstimatedMediaMIME(mime string) bool {
	return isMimePrefix(mime, "image/") ||
		isMimePrefix(mime, "video/") ||
		isMimePrefix(mime, "audio/") ||
		strings.EqualFold(strings.TrimSpace(mime), "application/pdf")
}

func estimateGeminiPartMetrics(p GeminiPart, depth int) (chars, media int) {
	chars = len(p.Text)
	if p.InlineData != nil && isEstimatedMediaMIME(p.InlineData.MimeType) {
		media++
	}
	if p.FileData != nil && isEstimatedMediaMIME(p.FileData.MimeType) {
		media++
	}
	if p.FunctionCall != nil {
		if b, err := json.Marshal(p.FunctionCall); err == nil {
			chars += len(b)
		}
	}
	if p.FunctionResponse != nil {
		chars += len(p.FunctionResponse.Name) + len(p.FunctionResponse.ID)
		if b, err := json.Marshal(p.FunctionResponse.Response); err == nil {
			chars += len(b)
		}
		if depth < 4 {
			for _, nested := range p.FunctionResponse.Parts {
				c, m := estimateGeminiPartMetrics(nested, depth+1)
				chars += c
				media += m
			}
		}
	}
	return chars, media
}

func ExtractRequestSignals(req *GeminiRequest) RequestSignals {
	var sig RequestSignals
	if req == nil {
		return sig
	}
	sig.MessageCount = len(req.Contents)
	sig.IsCompaction = IsCompactionRequest(req)
	toolNames := make(map[string]bool)
	for _, t := range req.Tools {
		if len(t.FunctionDeclarations) > 0 {
			sig.HasTools = true
		}
		for _, declaration := range t.FunctionDeclarations {
			if name := strings.ToLower(strings.TrimSpace(declaration.Name)); name != "" {
				toolNames[name] = true
			}
		}
	}
	sig.SubagentMode = detectSubagentMode(req, toolNames)

	totalChars, imageTokens := 0, 0
	var inspectPart func(GeminiPart, int)
	inspectPart = func(p GeminiPart, depth int) {
		if depth == 0 {
			chars, images := estimateGeminiPartMetrics(p, 0)
			totalChars += chars
			imageTokens += images * 1024
		}
		inspectMIME := func(mime string) {
			if isMimePrefix(mime, "image/") {
				sig.HasImage = true
			} else if isMimePrefix(mime, "video/") {
				sig.HasVideo = true
			}
		}
		if p.InlineData != nil {
			inspectMIME(p.InlineData.MimeType)
		}
		if p.FileData != nil {
			inspectMIME(p.FileData.MimeType)
		}
		if p.FunctionResponse != nil && depth < 4 {
			for _, nested := range p.FunctionResponse.Parts {
				inspectPart(nested, depth+1)
			}
		}
	}
	if sys := req.EffectiveSystem(); sys != nil {
		for _, p := range sys.Parts {
			inspectPart(p, 0)
			if sig.SystemPreview == "" && p.Text != "" {
				sig.SystemPreview = truncate(p.Text, 300)
			}
		}
	}
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			inspectPart(p, 0)
			if (c.Role == "" || c.Role == "user") && p.Text != "" {
				sig.LastUserPreview = truncate(p.Text, 300)
			}
		}
	}
	if totalChars > 0 {
		sig.ApproxInputTokens = max(1, totalChars/4)
	}
	sig.ApproxInputTokens += imageTokens
	return sig
}

// IsCompactionRequest recognizes only complete, plain-text final-turn
// fingerprints; quoted history and ordinary summary requests are excluded.
func IsCompactionRequest(req *GeminiRequest) bool {
	if req == nil || len(req.Contents) == 0 {
		return false
	}
	last := req.Contents[len(req.Contents)-1]
	if last.Role != "user" || len(last.Parts) == 0 {
		return false
	}
	texts := make([]string, 0, len(last.Parts))
	for _, p := range last.Parts {
		if p.Thought || p.ThoughtSignature != "" || p.InlineData != nil || p.FileData != nil || p.FunctionCall != nil || p.FunctionResponse != nil {
			return false
		}
		texts = append(texts, p.Text)
	}
	text := strings.Join(strings.Fields(strings.Join(texts, "\n")), " ")
	containsAll := func(values ...string) bool {
		for _, v := range values {
			if !strings.Contains(text, v) {
				return false
			}
		}
		return true
	}
	legacy := strings.HasPrefix(text, "You have been working on the task described above but have not yet completed it. Write a continuation summary that will allow you (or another instance of yourself) to resume work efficiently in a future context window where the full conversation history will NOT be available") &&
		containsAll("Do not call any tools, simply just provide the summary based on the information available in the current context window.",
			"1. **Task Overview**", "2. **Progress**", "3. **Key Findings**", "4. **Active Context**", "5. **Next Steps**", "6. **Commitments & Constraints**") &&
		strings.HasSuffix(text, "Wrap your response in <summary></summary> tags.")
	session := strings.HasPrefix(text, "Your main task now is to generate a continuation summary of this session.") &&
		containsAll("Another agent will read ONLY this summary to continue the work.",
			"1. Outstanding User Requests", "2. User Knowledge", "3. Work Accomplished", "4. Model Knowledge", "5. Files and Code", "6. Current Work and Next Steps") &&
		strings.HasSuffix(text, "Do not call any tools. You must respond directly with the summary without calling any tools or attempting further investigation.")
	return legacy || session
}

func detectSubagentMode(req *GeminiRequest, toolNames map[string]bool) string {
	if req == nil {
		return ""
	}
	var system strings.Builder
	if sys := req.EffectiveSystem(); sys != nil {
		for _, part := range sys.Parts {
			if part.Text != "" {
				system.WriteString(part.Text)
				system.WriteByte('\n')
			}
		}
	}
	sysLower := strings.ToLower(stripParentCustomizationBlocks(system.String()))
	isMainAntigravity := strings.Contains(sysLower, "you are antigravity")

	lastUserIdx := -1
	for i, content := range req.Contents {
		if content.Role != "" && !strings.EqualFold(content.Role, "user") {
			continue
		}
		for _, part := range content.Parts {
			if part.Text != "" {
				lastUserIdx = i
				break
			}
		}
	}
	var lastUserLower string
	if lastUserIdx >= 0 {
		var text strings.Builder
		for _, part := range req.Contents[lastUserIdx].Parts {
			text.WriteString(part.Text)
		}
		lastUserLower = strings.ToLower(strings.TrimSpace(stripParentCustomizationBlocks(text.String())))
	}
	sysPathLower := strings.ReplaceAll(sysLower, "\\", "/")
	hasSubagentSendMessageCue := containsAny(sysLower, "<subagent", "subagent", "parent", "conversation id") ||
		strings.Contains(lastUserLower, "[subagent:") ||
		toolNames["read_file"] || toolNames["run_command"]

	switch {
	case !isMainAntigravity && (strings.Contains(sysLower, "browser subagent") || toolNames["webview_browser"] || toolNames["click_browser_pixel"]):
		return "browser"
	case !isMainAntigravity && (strings.Contains(sysLower, "image-generator subagent") || strings.Contains(sysLower, "image generator subagent") || toolNames["generate_image_call"]):
		return "image-generator"
	case !isMainAntigravity && strings.Contains(sysLower, "research subagent"):
		return "research"
	case strings.Contains(sysLower, "<swarm_worker>") || strings.Contains(sysLower, "you have just started. you are @worker") ||
		(toolNames["swarm"] && strings.TrimSpace(sysLower) != "" && !isMainAntigravity):
		return "swarm"
	case containsAny(sysLower, "find-skills subagent", "name: find-skills", "npx skills find", "npx skills add", "skills.sh/") ||
		(!isMainAntigravity && (strings.HasPrefix(lastUserLower, "[subagent:find-skills]") ||
			strings.Contains(lastUserLower, "you are a find-skills subagent") ||
			(strings.Contains(lastUserLower, "/find-skills") && containsAny(lastUserLower, "skill.md", "skills.sh", "npx skills", "subagent")))):
		return "find-skills"
	case !isMainAntigravity &&
		(containsAny(sysLower, "you are a workflow agent", "run-workflow agent") ||
			strings.HasPrefix(lastUserLower, "[subagent:run-workflow]") ||
			(toolNames["finish"] && containsAny(sysLower, "workflow agent", "run-workflow", "run_workflow"))):
		return "run-workflow"
	case !isMainAntigravity && containsAny(sysLower, "<boost>", "deepcoder", "deepinvestigator", "improvement worker", "workerl0", "pipeline coordinator", "pipeline-coordinator", "pipeline_coordinator", "battle-clones"):
		return "boost"
	case !isMainAntigravity && (strings.Contains(sysPathLower, "you are a teamwork ") || strings.Contains(sysPathLower, ".agents/teamwork/") ||
		strings.Contains(sysPathLower, "scratch/teamwork/") || strings.Contains(sysLower, "you are dispatched by an agent, not the user") ||
		strings.Contains(lastUserLower, "you are dispatched by an agent, not the user")):
		return "teamwork"
	case (!isMainAntigravity && strings.HasPrefix(lastUserLower, "[subagent:self]")) || strings.Contains(sysLower, "<subagent_reminder>"):
		return "self"
	case toolNames["send_message"] && strings.TrimSpace(sysLower) != "" && !isMainAntigravity && hasSubagentSendMessageCue:
		return "custom"
	default:
		return ""
	}
}

func containsAny(text string, markers ...string) bool {
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func stripParentCustomizationBlocks(text string) string {
	for _, tag := range [...]struct{ open, close string }{
		{"<user_rules>", "</user_rules>"},
		{"<skills>", "</skills>"},
		{"<subagents>", "</subagents>"},
		{"<slash_commands>", "</slash_commands>"},
	} {
		text = stripCustomizationTag(text, tag.open, tag.close)
	}
	return text
}

// stripCustomizationTag uses one forward scan and builds output only after it
// finds a closed block. An unmatched opener remains literal in the output.
func stripCustomizationTag(text, openTag, closeTag string) string {
	var out strings.Builder
	copyFrom := 0
	pendingStart := -1
	changed := false
	for i := 0; i < len(text); {
		if pendingStart < 0 && hasFoldedPrefixASCII(text, i, openTag) {
			pendingStart = i
			i += len(openTag)
			continue
		}
		if pendingStart >= 0 && hasFoldedPrefixASCII(text, i, closeTag) {
			if !changed {
				changed = true
			}
			out.WriteString(text[copyFrom:pendingStart])
			copyFrom = i + len(closeTag)
			pendingStart = -1
			i = copyFrom
			continue
		}
		i++
	}
	if !changed {
		return text
	}
	out.WriteString(text[copyFrom:])
	return out.String()
}

func hasFoldedPrefixASCII(text string, at int, prefix string) bool {
	if at < 0 || len(text)-at < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		a, b := text[at+i], prefix[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}
