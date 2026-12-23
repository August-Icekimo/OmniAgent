# Codex — OmniAgent

OmniAgent is the HomeLab family AI assistant Cindy. Claude Code has been the primary development agent. Codex joins the existing development workflow and shares the project's engineering knowledge with Claude.

## Start of a session

Read these files before working on the project:

1. [Engineering constitution](omni-agent/AGENT.md) — shared architecture and development rules.
2. [Multi-agent workflow](WORKFLOW.md) — OpenSpec, backlog, sprint and handoff conventions.
3. [Claude Code supplement](omni-agent/CLAUDE.md) — project confirmation rules, commit conventions and model configuration.
4. [Codex memory](MEMORY.md) — durable lessons, user preferences and context for future sessions.

Read the relevant `omni-agent/openspec/specs/` documents, current change records and implementation before making changes. Check the latest sprint and working tree when resuming development. For Cindy's personality and prompt behavior, consult `omni-agent/SOUL.md`.

## Working with the project

- Follow the shared engineering constitution and OpenSpec workflow, including the existing WIP limit.
- Reuse established implementation patterns and respect the work of other agents.
- Apply the project confirmation rules in `omni-agent/CLAUDE.md` when they are relevant to the task.
- Keep model IDs and provider settings in `omni-agent/brain/config/routing_config.json`, as specified by the project.
- When asked to make a commit, follow the project's Traditional Chinese commit message convention.

## Maintaining memory

At the end of a task, update `MEMORY.md` whenever the work establishes a durable preference, a reusable lesson, a decision or context worth retaining across sessions. Keep entries concise, date significant observations, and link to the relevant code, specification or change record. Correct stale information when discovered.

Use the existing OpenSpec records for requirements, decisions and task progress. Keep memory free of credentials, private family data and conversation transcripts.
