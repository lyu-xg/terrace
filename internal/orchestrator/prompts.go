package orchestrator

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	terrace "github.com/lyu-xg/terrace"

	"github.com/lyu-xg/terrace/internal/model"
)

var turnSenders = map[string]string{
	"user":          "direct user message",
	"coordinator":   "Coordinator assignment",
	"worker_report": "worker update",
}

const promptDirectory = "app/prompt_text/"

// BuildSystemContext keeps standing instructions ahead of the variable project snapshot.
func (o *Orchestrator) BuildSystemContext(project model.Project, thread model.Thread, query string) (string, error) {
	memory, err := o.store.ListMemory(project.ID, "")
	if err != nil {
		return "", fmt.Errorf("list project memory: %w", err)
	}
	library, err := o.store.ListLibrary(project.ID)
	if err != nil {
		return "", fmt.Errorf("list project library: %w", err)
	}
	threads, err := o.store.ListThreads(project.ID)
	if err != nil {
		return "", fmt.Errorf("list project threads: %w", err)
	}

	o.mu.Lock()
	promptCfg := o.promptConfig
	o.mu.Unlock()

	isCoordinator := thread.Role == "coordinator"
	headlessCoord := isCoordinator && promptCfg.HeadlessPersona
	roleFile := "worker.md"
	if isCoordinator {
		if headlessCoord {
			roleFile = "coordinator_headless.md"
		} else {
			roleFile = "coordinator.md"
		}
	}
	role, err := terrace.PromptFS.ReadFile(promptDirectory + roleFile)
	if err != nil {
		return "", err
	}

	extraPrompt := strings.TrimFunc(promptCfg.ExtraSystemPrompt, promptWhitespace)
	instructions := strings.TrimFunc(project.CustomInstructions, promptWhitespace)

	var parts []string
	if headlessCoord {
		persona := extraPrompt
		if persona == "" {
			persona = instructions
		}
		if persona != "" {
			parts = append(parts, "# Persona and Standing Instructions\n\n"+persona)
		}
		parts = append(parts, strings.TrimSpace(string(role)))
		if instructions != "" && instructions != persona {
			parts = append(parts, "## Standing Project Instructions\n"+instructions)
		}
	} else {
		parts = append(parts, strings.TrimSpace(string(role)))
		if !o.approvalCards {
			parts = append(parts, "Approval cards are disabled for this runtime. Ask the user for missing authorization through the available handoff or directly in the Coordinator thread.")
		}
		includeProjectInstructions := instructions != "" &&
			!(promptCfg.HeadlessPersona && extraPrompt != "" && instructions == extraPrompt)
		if includeProjectInstructions {
			parts = append(parts, "## Standing Project Instructions\n"+instructions)
		}
		if isCoordinator && extraPrompt != "" && extraPrompt != instructions {
			heading := "## Standing Project Instructions\n"
			if includeProjectInstructions {
				heading = "## Additional Instructions\n"
			}
			parts = append(parts, heading+extraPrompt)
		}
	}
	if !isCoordinator {
		if playbook := strings.TrimFunc(project.WorkerPlaybook, promptWhitespace); playbook != "" {
			parts = append(parts, "## Worker playbook\n\n"+playbook)
		}
		report, err := terrace.PromptFS.ReadFile(promptDirectory + "worker_report.md")
		if err != nil {
			return "", err
		}
		parts = append(parts, strings.TrimSpace(string(report)))
	}

	var repos []model.ProjectRepo
	if isCoordinator {
		repos, err = o.store.ListProjectRepos(project.ID)
		if err != nil {
			return "", fmt.Errorf("list project repositories: %w", err)
		}
	} else {
		query = thread.Title + "\n" + query
	}
	parts = append(parts, workspaceContext(project, thread, threads, repos))
	if file := projectApprovalPolicyFile(project.ApprovalMode); file != "" {
		policy, err := terrace.PromptFS.ReadFile(promptDirectory + file)
		if err != nil {
			return "", err
		}
		parts = append(parts, strings.TrimSpace(string(policy)))
	}
	parts = append(parts, model.ProjectSnapshotHeading)
	if active := workerContext(threads, headlessCoord); active != "" {
		parts = append(parts, active)
	}
	if len(memory) > 0 {
		parts = append(parts, memoryContext(memory, query))
	}
	if len(library) > 0 {
		parts = append(parts, libraryContext(library))
	}
	return strings.Join(parts, "\n\n") + "\n", nil
}

func projectApprovalPolicyFile(mode string) string {
	switch mode {
	case model.ApprovalModeAutoLocal:
		return "approval_auto_local.md"
	case model.ApprovalModeAutoAll:
		return "approval_auto_all.md"
	default:
		return ""
	}
}

func workspaceContext(project model.Project, thread model.Thread, threads []model.Thread, repos []model.ProjectRepo) string {
	workspace := []string{
		model.ProjectContextHeading,
		"- Project: " + strings.Join(splitPromptLines(project.Name), " "),
		fmt.Sprintf("- Primary workspace: `%s`", project.WorkspacePath),
		fmt.Sprintf("- Your working directory: `%s`", thread.Workdir),
	}
	if thread.Role == "coordinator" {
		workspace = append(workspace, "", "## Project Repositories")
		for _, repo := range repos {
			label := singleLine(repo.Name)
			if repo.IsDefault {
				label += " (default)"
			}
			workspace = append(workspace, fmt.Sprintf("- %s — ID `%s`, path `%s`", label, repo.ID, singleLine(repo.Path)))
		}
		workspace = append(workspace, "Use the repository ID or name as `repo` when spawning a worker. Omit it for the default.")
	} else {
		if thread.Repo != "" {
			workspace = append(workspace, fmt.Sprintf("- Your repository: %s", singleLine(thread.Repo)))
		}
		if thread.CheckoutPath != "" {
			workspace = append(workspace, fmt.Sprintf("- Your managed checkout: `%s`", singleLine(thread.CheckoutPath)))
		}
		workspace = append(workspace, "- Your thread: "+threadLink(thread))
		for _, other := range threads {
			if other.Role == "coordinator" {
				workspace = append(workspace, "- Project Coordinator: "+threadLink(other))
				break
			}
		}
	}
	if thread.BranchName != "" {
		workspace = append(workspace, fmt.Sprintf("- Your branch: `%s` (from `%s`)", thread.BranchName, thread.BaseBranch))
		if thread.CheckoutPath != "" {
			workspace = append(workspace, "- Make edits in your managed checkout and keep them on your assigned branch.")
		}
	}
	if project.Description != "" {
		workspace = append(workspace, "", "Project description")
		for _, line := range splitPromptLines(project.Description) {
			workspace = append(workspace, "> "+line)
		}
	}
	return strings.Join(workspace, "\n")
}

const memorySnapshotLimit = 8
const memoryPreviewLimit = 180

func memoryContext(memory []model.MemoryItem, query string) string {
	type candidate struct {
		item    model.MemoryItem
		score   int
		updated time.Time
	}

	queryTerms := memoryTerms(truncate(query, 2000))
	ranked := make([]candidate, 0, len(memory))
	for _, item := range memory {
		if item.SupersededBy != "" {
			continue
		}
		score := 0
		if len(queryTerms) > 0 {
			keyTerms, contentTerms := memoryTerms(item.Key), memoryTerms(item.Content)
			for term := range queryTerms {
				if keyTerms[term] {
					score += 3
				} else if contentTerms[term] {
					score++
				}
			}
		}
		updated, _ := time.Parse(time.RFC3339Nano, item.UpdatedAt)
		ranked = append(ranked, candidate{item, score, updated})
	}
	slices.SortFunc(ranked, func(a, b candidate) int {
		if order := cmp.Compare(b.score, a.score); order != 0 {
			return order
		}
		if len(queryTerms) == 0 && a.item.Pinned != b.item.Pinned {
			if a.item.Pinned {
				return -1
			}
			return 1
		}
		if order := b.updated.Compare(a.updated); order != 0 {
			return order
		}
		return cmp.Or(cmp.Compare(a.item.Category, b.item.Category), cmp.Compare(a.item.Key, b.item.Key), cmp.Compare(a.item.ID, b.item.ID))
	})

	lines := []string{"## Shared Project Memory (Live Snapshot)"}
	shown := min(memorySnapshotLimit, len(ranked))
	for _, entry := range ranked[:shown] {
		item := entry.item
		snippet := singleLine(item.Content)
		if head := truncate(snippet, memoryPreviewLimit); head != snippet {
			snippet = truncate(head, memoryPreviewLimit-1) + "\u2026"
		}
		lines = append(lines, fmt.Sprintf("- **[%s] %s** (updated_at: %s): %s", singleLine(item.Category), singleLine(item.Key), item.UpdatedAt, snippet))
	}
	if remaining := len(memory) - shown; remaining > 0 {
		lines = append(lines, fmt.Sprintf("*(%d entries outside this snapshot. Use `project_memory_search` or `project_memory_list` for full entries.)*", remaining))
	}
	return strings.Join(lines, "\n")
}

// Use whole words for alphabetic text and adjacent Han characters for Chinese text.
func memoryTerms(text string) map[string]bool {
	terms := make(map[string]bool)
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) || unicode.Is(unicode.Han, r)
	}) {
		if len(word) < 3 {
			continue
		}
		switch word {
		case "and", "are", "can", "for", "from", "has", "have", "how", "into", "its", "please", "should", "the", "that", "this", "use", "was", "what", "when", "will", "with", "you", "your":
			continue
		}
		terms[word] = true
	}
	var previous rune
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			if previous != 0 {
				terms[string([]rune{previous, r})] = true
			}
			previous = r
		} else {
			previous = 0
		}
	}
	return terms
}

func libraryContext(library []model.LibraryItem) string {
	const limit = 8
	lines := []string{"## Project Library Index (use `project_library_search` / `project_library_read`)"}
	for _, item := range library[:min(limit, len(library))] {
		tagText := ""
		if len(item.Tags) > 0 {
			tags := make([]string, len(item.Tags))
			for i, tag := range item.Tags {
				tags[i] = singleLine(tag)
			}
			tagText = " [" + strings.Join(tags, ", ") + "]"
		}
		lines = append(lines, fmt.Sprintf("- `%s` — **%s** (%s%s)", item.ID, singleLine(item.Title), singleLine(item.Kind), tagText))
	}
	if remaining := len(library) - limit; remaining > 0 {
		lines = append(lines, fmt.Sprintf("*(+%d more files — use `project_library_search`)*", remaining))
	}
	return strings.Join(lines, "\n")
}

func workerContext(threads []model.Thread, headless bool) string {
	var active []model.Thread
	for _, thread := range threads {
		if thread.Role == "worker" && thread.Status != "resolved" {
			active = append(active, thread)
		}
	}
	if len(active) == 0 {
		return ""
	}
	slices.SortStableFunc(active, func(a, b model.Thread) int {
		return cmp.Compare(workerPriority(a), workerPriority(b))
	})
	heading := "## Active Project Threads"
	if headless {
		heading = "## Active Background Tasks (Internal — do not reveal to the user)"
	}
	lines := []string{heading}
	shown := min(8, len(active))
	for _, thread := range active[:shown] {
		branch := ""
		if thread.BranchName != "" {
			branch = " branch=`" + thread.BranchName + "`"
		}
		summary := thread.LastSummary
		if request := thread.PendingRequest; request != nil && request.Status == "pending" {
			summary = "Pending " + request.Kind + " (" + request.Owner + "): " + request.Question
		}
		ref := threadLink(thread)
		if headless {
			title := singleLine(thread.Title)
			if title == "" {
				title = thread.ID
			}
			ref = fmt.Sprintf("`%s` — %s", thread.ID, title)
		}
		lines = append(lines, fmt.Sprintf("- %s [%s] (%s:%s%s)%s",
			ref, thread.Status, thread.Driver, thread.Model, branch, summarySuffix(summary, 120)))
	}
	if remaining := len(active) - shown; remaining > 0 {
		if headless {
			lines = append(lines, fmt.Sprintf("*(%d more active background tasks. Use `list_worker_threads` for details.)*", remaining))
		} else {
			lines = append(lines, fmt.Sprintf("*(%d more active threads. Use Terrace's thread listing for details.)*", remaining))
		}
	}
	return strings.Join(lines, "\n")
}

func workerPriority(thread model.Thread) int {
	if thread.PendingRequest != nil && thread.PendingRequest.Status == "pending" {
		return 0
	}
	if thread.Status == "running" {
		return 1
	}
	return 2
}

func summarySuffix(value string, limit int) string {
	if preview := singleLinePreview(value, limit); preview != "" {
		return " — " + preview
	}
	return ""
}

func singleLinePreview(value string, limit int) string {
	return truncate(singleLine(value), limit)
}

func singleLine(value string) string {
	return strings.Join(strings.FieldsFunc(value, promptWhitespace), " ")
}

func promptWhitespace(r rune) bool {
	return unicode.IsSpace(r) || r >= '\x1c' && r <= '\x1f'
}

// Match the line boundaries used by the Python context builder, including CRLF,
// Unicode line separators, and the omitted empty line after a final separator.
var promptLineBreaks = strings.NewReplacer(
	"\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n",
	"\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n",
)

func splitPromptLines(value string) []string {
	if value == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(promptLineBreaks.Replace(value), "\n"), "\n")
}

func formatPromptWithAttachments(prompt string, attachments []model.Attachment) string {
	if len(attachments) == 0 {
		return prompt
	}
	lines := []string{"[User Attached Files — inspect directly using your file/image reading tools]"}
	for _, attachment := range attachments {
		kind := attachment.MimeType
		if attachment.IsImage {
			kind = "image"
		} else if kind == "" {
			kind = "file"
		}
		lines = append(lines, fmt.Sprintf("- `%s` (%s, %d bytes) -> `%s`",
			attachment.Filename, kind, attachment.SizeBytes, attachment.FilePath))
	}
	body := strings.TrimFunc(prompt, promptWhitespace)
	if body == "" {
		body = "Please inspect the attached file(s)."
	}
	return strings.Join(lines, "\n") + "\n\n" + body
}
