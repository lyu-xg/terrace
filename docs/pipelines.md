# Verified change pipelines

A project task tracks one change in one repository. For example, an API change can wait for a database migration to land. Only a task marked `done` satisfies a dependency. The Markdown board and individual worker plans stay separate.

## Before starting

In project settings, expand **Worktree setup**. Configure the branch check command and enable automatic checks only for a project whose repositories, setup commands and checks you trust. A repository-specific check command overrides the project command. Checks execute repository code on this machine. The pipeline records the effective command digest and refuses to continue after a change.

Choose two installed local runtimes with explicit model names from different known families. The reviewer needs a strict read-only driver by default. **Allow cooperative read-only review** also permits plan-only reviewers. Cooperative mode relies on the reviewer following instructions. A clean checkout and unchanged commit are checked before and after the review. These checks cannot detect writes outside the checkout or changes reverted before inspection.

## Create and run

The Coordinator can use `create_project_task` with a request like this. Replace the example models with available models from `list_worker_runtimes`.

```json
{
  "title": "Add a migration",
  "brief": "Add the migration and tests for existing databases.",
  "writer": {"driver": "codex", "model": "gpt-5"},
  "reviewer": {"driver": "claude", "model": "claude-sonnet-4"},
  "requires": [],
  "max_fix_rounds": 2
}
```

Use `repo` for an optional repository ID or name. Pass prerequisite task IDs in `requires`. Open **Tasks** in the selected project to start the draft and inspect attempts, findings and file overlaps. The Coordinator can also use `list_project_tasks`, `get_project_task`, `start_project_task`, `cancel_project_task` and `resume_project_task`. Mutations of existing tasks need `task_id` and `expected_revision` from the latest read.

The browser uses `GET` and `POST /api/projects/{project}/tasks`, `GET /api/projects/{project}/tasks/{task}` and `POST` to the task's `/start`, `/cancel` or `/resume` endpoint. A stale revision returns HTTP 409. Reload before acting again.

The baseline is pinned when dependencies are complete. A dedicated writer commits a change, the configured check runs, and a fresh reviewer inspects the checked commit. A failed check or requested change may send the writer back for a fix. The default limit is two fix turns. The allowed range is zero through five. Overlapping paths in other active worktrees block readiness. Disjoint paths do not guarantee that changes work together.

Use **Resume** after resolving a conflict or restoring a required setting. Interrupted checks require explicit recovery. Cancel and create another task for an ambiguous implementation, a changed baseline or exhausted fixes. Cancellation keeps the history and does not undo commits. At **Ready to land**, open the writer and use the existing branch review action to land explicitly. The pipeline never merges or pushes automatically.

## Repository presets

Enable repository presets in project settings and pass `"pipeline": "verified-change"` to read `.terrace/pipelines/verified-change.yaml` from the baseline commit.

```yaml
version: 1
name: verified-change
stages: [implement, check_cmd, independent_review, conflict_radar, ready_to_land]
max_fix_rounds: 2
```

The preset can repeat independent review up to three times total. It cannot add commands, include files, interpolate values or bypass a mandatory stage. Changes on the worker branch cannot alter the admitted preset.

Schema 53 adds project tasks and opt-in settings. Existing projects remain disabled until configured. Keep a compatible backup before upgrading. Older binaries reject this database version.
