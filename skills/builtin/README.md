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
