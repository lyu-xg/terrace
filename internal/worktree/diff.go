package worktree

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

type diffMetrics struct {
	statusLines  []string
	dirty        bool
	untracked    []string
	hasHead      bool
	aheadCommits int
	files        []model.DiffFileStat
	additions    int
	deletions    int
}

func hasHeadCommit(workdir string) (bool, error) {
	if _, err := commitAt(workdir, "HEAD"); err == nil {
		return true, nil
	} else if _, symErr := git(workdir, "symbolic-ref", "--quiet", "HEAD"); symErr == nil {
		// Valid symbolic HEAD pointing to an unborn branch (zero commits yet).
		return false, nil
	} else {
		return false, err
	}
}

// gitForPaths places literal pathspecs after the revision/option separator.
// An empty selection means the whole checkout.
func gitForPaths(dir string, paths []string, args ...string) (string, error) {
	cmd := append([]string{"--literal-pathspecs"}, args...)
	cmd = append(cmd, "--")
	return git(dir, append(cmd, paths...)...)
}

func collectDiffMetrics(workdir, branch, baseBranch, headRef, baseRef string, paths []string) (diffMetrics, error) {
	var m diffMetrics

	status, err := gitForPaths(workdir, paths, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return m, fmt.Errorf("git status: %w", err)
	}
	for line := range strings.SplitSeq(status, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m.statusLines = append(m.statusLines, line)
	}
	m.dirty = len(m.statusLines) > 0

	// Machine-readable paths preserve tabs, newlines, and non-ASCII filenames.
	otherFiles, err := gitForPaths(workdir, paths, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return m, fmt.Errorf("git ls-files: %w", err)
	}
	if otherFiles != "" {
		m.untracked = strings.Split(strings.TrimSuffix(otherFiles, "\x00"), "\x00")
	}

	m.hasHead = true
	if headRef == "HEAD" {
		m.hasHead, err = hasHeadCommit(workdir)
		if err != nil {
			return m, fmt.Errorf("resolve HEAD: %w", err)
		}
		if !m.hasHead {
			return m, nil
		}
	}

	statBase := headRef
	if baseBranch != "" && baseBranch != branch {
		statBase = ""
		if baseRef != "" {
			if mergeBase, err := git(workdir, "merge-base", baseRef, headRef); err == nil {
				statBase = strings.TrimSpace(mergeBase)
			} else if !exitCode(err, 1) {
				return m, fmt.Errorf("git merge-base: %w", err)
			}
			count, err := git(workdir, "rev-list", "--count", baseRef+".."+headRef, "--")
			if err != nil {
				return m, fmt.Errorf("git rev-list: %w", err)
			}
			ahead, err := strconv.Atoi(strings.TrimSpace(count))
			if err != nil {
				return m, fmt.Errorf("parse ahead commit count: %w", err)
			}
			m.aheadCommits = ahead
		}
	}
	if statBase != "" {
		stats, err := gitForPaths(workdir, paths, "diff", "--no-ext-diff", "--find-renames", "--numstat", "-z", statBase)
		if err != nil {
			return m, fmt.Errorf("git diff numstat: %w", err)
		}
		m.files, m.additions, m.deletions = parseNumstat(stats)
	}
	return m, nil
}

// GetDiffStat returns lightweight branch and numstat counts without generating patch text.
func (m *Manager) GetDiffStat(workdir, baseBranch string) model.DiffStat {
	if !m.IsGitRepo(workdir) {
		return model.DiffStat{}
	}
	branch := m.GetCurrentBranch(workdir)
	stat := model.DiffStat{IsGit: true, Branch: branch, BaseBranch: baseBranch}

	var baseRef string
	if baseBranch != "" && baseBranch != branch {
		baseRef = resolveBaseCommit(workdir, baseBranch)
	}
	metrics, err := collectDiffMetrics(workdir, branch, baseBranch, "HEAD", baseRef, nil)
	if err != nil {
		slog.Warn("worktree diff stat failed", "workdir", workdir, "error", err)
		stat.Error = err.Error()
		return stat
	}
	stat.Dirty = metrics.dirty
	stat.AheadCommits = metrics.aheadCommits
	stat.Additions = metrics.additions
	stat.Deletions = metrics.deletions
	stat.FilesChanged = len(metrics.files) + len(metrics.untracked)
	return stat
}

func parseNumstat(stats string) ([]model.DiffFileStat, int, int) {
	var files []model.DiffFileStat
	var totalAdd, totalDel int
	records := strings.Split(stats, "\x00")
	for i := 0; i < len(records)-1; i++ {
		columns := strings.SplitN(records[i], "\t", 3)
		if len(columns) != 3 {
			continue
		}
		path := columns[2]
		if path == "" {
			// Git emits an empty pathname followed by old and new names for a rename.
			if i+2 >= len(records)-1 {
				break
			}
			path = records[i+2]
			i += 2
		}
		additions, _ := strconv.Atoi(columns[0])
		deletions, _ := strconv.Atoi(columns[1])
		totalAdd += additions
		totalDel += deletions
		files = append(files, model.DiffFileStat{
			Path: path, Additions: additions, Deletions: deletions,
		})
	}
	return files, totalAdd, totalDel
}

func (m *Manager) GetDiffSummary(workdir, baseBranch string, opts model.DiffOptions) model.DiffSummary {
	if !m.IsGitRepo(workdir) {
		return model.DiffSummary{Files: []model.DiffFileStat{}}
	}
	branch := m.GetCurrentBranch(workdir)
	return diffSummary(workdir, branch, baseBranch, "HEAD", resolveBaseCommit(workdir, baseBranch), opts)
}

// GetDiffSummaryAt uses the same committed refs as the branch review snapshot.
func (m *Manager) GetDiffSummaryAt(dir, branch, base string, state BranchState, opts model.DiffOptions) model.DiffSummary {
	return diffSummary(dir, branch, base, state.HeadSHA, state.BaseSHA, opts)
}

func diffSummary(workdir, branch, baseBranch, headRef, baseRef string, opts model.DiffOptions) model.DiffSummary {
	summary := model.DiffSummary{IsGit: true, Branch: branch, BaseBranch: baseBranch, Files: []model.DiffFileStat{}}

	metrics, err := collectDiffMetrics(workdir, branch, baseBranch, headRef, baseRef, opts.Paths)
	if err != nil {
		slog.Warn("worktree diff summary failed", "workdir", workdir, "error", err)
		summary.Error = err.Error()
		return summary
	}
	summary.Status = strings.Join(metrics.statusLines, "\n")
	summary.Dirty = metrics.dirty
	summary.AheadCommits = metrics.aheadCommits
	summary.Additions = metrics.additions
	summary.Deletions = metrics.deletions
	summary.Files = append(summary.Files, metrics.files...)
	for _, path := range metrics.untracked {
		summary.Files = append(summary.Files, model.DiffFileStat{Path: path, Untracked: true})
	}

	if opts.StatOnly {
		return summary
	}

	var parts []string
	// Keep patch headers predictable for per-line review anchors.
	patchArgs := []string{"diff", "--no-ext-diff", "--no-color", "--src-prefix=a/", "--dst-prefix=b/"}
	if metrics.hasHead {
		if baseBranch != "" && baseBranch != summary.Branch && baseRef != "" && metrics.aheadCommits > 0 {
			diff, err := gitForPaths(workdir, opts.Paths, append(patchArgs, baseRef+"..."+headRef)...)
			if err != nil {
				slog.Warn("worktree committed diff failed", "workdir", workdir, "error", err)
				summary.Error = fmt.Errorf("git diff committed: %w", err).Error()
				return summary
			}
			if strings.TrimSpace(diff) != "" {
				parts = append(parts, fmt.Sprintf("### Committed changes (%d commit(s) ahead of %s)\n%s",
					summary.AheadCommits, baseBranch, diff))
			}
		}
		diff, err := gitForPaths(workdir, opts.Paths, append(patchArgs, headRef)...)
		if err != nil {
			slog.Warn("worktree uncommitted diff failed", "workdir", workdir, "error", err)
			summary.Error = fmt.Errorf("git diff uncommitted: %w", err).Error()
			return summary
		}
		if strings.TrimSpace(diff) != "" {
			parts = append(parts, "### Uncommitted changes\n"+diff)
		}
	}
	if len(metrics.untracked) > 0 {
		paths := make([]string, 0, len(metrics.untracked))
		for _, path := range metrics.untracked {
			if strings.ContainsAny(path, "\r\n") {
				path = strconv.Quote(path)
			}
			paths = append(paths, path)
		}
		parts = append(parts, "### Untracked files\n+ "+strings.Join(paths, "\n+ "))
	}

	summary.Diff = strings.Join(parts, "\n\n")
	maxDiffChars := max(0, opts.MaxChars)
	if utf8.RuneCountInString(summary.Diff) > maxDiffChars {
		runes := []rune(summary.Diff)
		summary.Diff = string(runes[:maxDiffChars]) + "\n\n... [diff truncated] ..."
		summary.Truncated = true
	}
	return summary
}
