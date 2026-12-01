package worktree

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

// GetDiffStat returns lightweight branch and numstat counts without generating patch text.
func (m *Manager) GetDiffStat(workdir, baseBranch string) model.DiffStat {
	if !m.IsGitRepo(workdir) {
		return model.DiffStat{}
	}
	branch := m.GetCurrentBranch(workdir)
	stat := model.DiffStat{IsGit: true, Branch: branch, BaseBranch: baseBranch}

	status, _ := git(workdir, "status", "--porcelain", "--untracked-files=normal")
	for line := range strings.SplitSeq(status, "\n") {
		if strings.TrimSpace(line) != "" {
			stat.Dirty = true
			break
		}
	}

	otherFiles, _ := git(workdir, "ls-files", "--others", "--exclude-standard", "-z")
	untrackedCount := 0
	if otherFiles != "" {
		untrackedCount = len(strings.Split(strings.TrimSuffix(otherFiles, "\x00"), "\x00"))
	}

	statBase := "HEAD"
	if baseBranch != "" && baseBranch != branch {
		statBase = ""
		if baseRef := resolveBaseCommit(workdir, baseBranch); baseRef != "" {
			if mergeBase, err := git(workdir, "merge-base", baseRef, "HEAD"); err == nil {
				statBase = strings.TrimSpace(mergeBase)
			}
			count, _ := git(workdir, "rev-list", "--count", baseRef+"..HEAD", "--")
			stat.AheadCommits, _ = strconv.Atoi(strings.TrimSpace(count))
		}
	}
	if statBase != "" {
		stats, _ := git(workdir, "diff", "--no-ext-diff", "--find-renames", "--numstat", "-z", statBase, "--")
		files, additions, deletions := parseNumstat(stats)
		stat.Additions = additions
		stat.Deletions = deletions
		stat.FilesChanged = len(files)
	}
	stat.FilesChanged += untrackedCount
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

func (m *Manager) GetDiffSummary(workdir, baseBranch string, maxDiffChars int) model.DiffSummary {
	if !m.IsGitRepo(workdir) {
		return model.DiffSummary{Files: []model.DiffFileStat{}}
	}
	branch := m.GetCurrentBranch(workdir)
	return diffSummary(workdir, branch, baseBranch, "HEAD", resolveBaseCommit(workdir, baseBranch), maxDiffChars)
}

// GetDiffSummaryAt uses the same committed refs as the branch review snapshot.
func (m *Manager) GetDiffSummaryAt(dir, branch, base string, state BranchState, maxDiffChars int) model.DiffSummary {
	return diffSummary(dir, branch, base, state.HeadSHA, state.BaseSHA, maxDiffChars)
}

func diffSummary(workdir, branch, baseBranch, headRef, baseRef string, maxDiffChars int) model.DiffSummary {
	summary := model.DiffSummary{IsGit: true, Branch: branch, BaseBranch: baseBranch, Files: []model.DiffFileStat{}}

	status, _ := git(workdir, "status", "--porcelain", "--untracked-files=normal")
	var statusLines []string
	for line := range strings.SplitSeq(status, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		statusLines = append(statusLines, line)
	}
	summary.Status = strings.Join(statusLines, "\n")
	summary.Dirty = len(statusLines) > 0

	// Machine-readable paths preserve tabs, newlines, and non-ASCII filenames.
	otherFiles, _ := git(workdir, "ls-files", "--others", "--exclude-standard", "-z")
	untracked := strings.Split(strings.TrimSuffix(otherFiles, "\x00"), "\x00")
	if otherFiles == "" {
		untracked = nil
	}

	var parts []string
	// Keep patch headers predictable for per-line review anchors.
	patchArgs := []string{"diff", "--no-ext-diff", "--no-color", "--src-prefix=a/", "--dst-prefix=b/"}
	statBase := headRef
	if baseBranch != "" && baseBranch != summary.Branch {
		statBase = ""
		if baseRef != "" {
			if mergeBase, err := git(workdir, "merge-base", baseRef, headRef); err == nil {
				statBase = strings.TrimSpace(mergeBase)
			}
			count, _ := git(workdir, "rev-list", "--count", baseRef+".."+headRef, "--")
			summary.AheadCommits, _ = strconv.Atoi(strings.TrimSpace(count))
			if summary.AheadCommits > 0 {
				diff, _ := git(workdir, append(patchArgs, baseRef+"..."+headRef, "--")...)
				if strings.TrimSpace(diff) != "" {
					parts = append(parts, fmt.Sprintf("### Committed changes (%d commit(s) ahead of %s)\n%s",
						summary.AheadCommits, baseBranch, diff))
				}
			}
		}
	}
	diff, _ := git(workdir, append(patchArgs, headRef, "--")...)
	if strings.TrimSpace(diff) != "" {
		parts = append(parts, "### Uncommitted changes\n"+diff)
	}
	if len(untracked) > 0 {
		paths := make([]string, 0, len(untracked))
		for _, path := range untracked {
			if strings.ContainsAny(path, "\r\n") {
				path = strconv.Quote(path)
			}
			paths = append(paths, path)
		}
		parts = append(parts, "### Untracked files\n+ "+strings.Join(paths, "\n+ "))
	}

	summary.Diff = strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(summary.Diff) > maxDiffChars {
		runes := []rune(summary.Diff)
		if maxDiffChars < 0 {
			maxDiffChars = max(0, len(runes)+maxDiffChars)
		}
		summary.Diff = string(runes[:maxDiffChars]) + "\n\n... [diff truncated] ..."
		summary.Truncated = true
	}

	if statBase != "" {
		stats, _ := git(workdir, "diff", "--no-ext-diff", "--find-renames", "--numstat", "-z", statBase, "--")
		files, additions, deletions := parseNumstat(stats)
		summary.Additions += additions
		summary.Deletions += deletions
		summary.Files = append(summary.Files, files...)
	}
	for _, path := range untracked {
		summary.Files = append(summary.Files, model.DiffFileStat{Path: path, Untracked: true})
	}
	return summary
}
