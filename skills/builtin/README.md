# Skills shipped inside the mini binary

Each subdirectory here is one builtin skill: a directory holding a `SKILL.md`
with `name` and `description` frontmatter. The tree is compiled into the binary
by `//go:embed` in `../embed.go` and extracted to `~/.mini/skills` at process
start, which is where the catalog reads it from.

Two consequences for anyone looking at `~/.mini/skills` on disk:

- It is **regenerated on upgrade**, and mini deletes the entries it wrote. It is
  the wrong place for an override. Put one in `~/.agents/skills` (or the project's
  `.agents/skills`), which is scanned first and therefore wins.
- Mini will not delete anything it did not write here, and it says so at startup
  rather than clearing the directory for you.

Builtin skills are held to a stricter standard than user skills, because they are
the only ones whose text mini controls and they appear in every session's catalog:
a body of at most 150 lines, and a description that says when to load the skill
without summarising what it does — a summarised workflow gets obeyed instead of
read. See `docs/skills-memory-survey.md` §12.1–12.2.

## Provenance

These bodies are distillations, not copies: the wording here is mini's, the method is
inherited from three MIT-licensed skill packs, each of which is credited with the parts it
contributed.

  go-skills        Copyright (c) 2026 Steve Francia        https://github.com/spf13/go-skills
  ponytail         Copyright (c) 2026 DietrichGebert        https://github.com/DietrichGebert/ponytail
  superpowers      Copyright (c) 2025 Jesse Vincent         https://github.com/obra/superpowers

All three are MIT-licensed; the licence permits reproduction and adaptation with this
notice retained, which is what the section is for. Where a line below is quoted rather
than rewritten, the quote is attributed in the body itself.

| builtin | distilled from |
|---|---|
| `authoring-skills` | superpowers `writing-skills` and its `references/discovery.md`; the description standard in go-skills `CONTRIBUTING.md` |
| `capturing-lessons` | superpowers `diagnosing-superpowers` transcript detectors; go-skills `docs/topic-strategy.md`; mini's own survey §7.10 |
| `auditing-skills` | superpowers `writing-skills` testing and bulletproofing sections; go-skills `REVIEW.md` and its ratchet log |
| `coding-principles` | the necessity ladder in go-skills `go`; ponytail's minimal-change discipline |
| `writing-tests` | superpowers `test-driven-development` and `writing-good-tests.md`; go-skills testing reference; ponytail |
| `parallel-work` | superpowers `using-git-worktrees` and `dispatching-parallel-agents` |
| `adversarial-review` | superpowers `requesting-code-review` and `subagent-driven-development` reviewer prompts; ponytail `review` for the finding format |
| `adjudicating-findings` | superpowers `receiving-code-review`, `executing-plans`, and `subagent-driven-development` references |
| `debugging` | superpowers `systematic-debugging`; the "tool is not lying to you" ordering from go-skills |
| `design-review` | go-skills `go-spec-reviewer`, including its calibration rules |

Language-specific material from those packs stayed out on purpose: these ten carry method
only, so a fresh mini with nothing installed has a working approach to the work and no
facts about any particular ecosystem. Domain packs remain something each user installs.
