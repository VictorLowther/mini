package ui

// Session ▸ Promote, the window's half of §7.7 step 12. Promotion is the one
// learned-skill operation no surveyed harness offers (§7.10), and it is cheap on disk -
// a rename between two roots - so the whole design question is where a human can see
// that it exists and what it is about to do. It sits on the Session menu rather than
// inside Skills because its subject is which scope a file lives in, not what any skill
// says, and it is a submenu rather than a dialog because the list is the answer to
// "what could I move", which a text field cannot show.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"fyne.io/fyne/v2"

	"github.com/VictorLowther/mini/skills"
)

// promoteItems builds the submenu. Like skillItems and memoryItems it separates the
// states a human can actually be in - nothing showing, a conversation with no learned
// roots, learned roots with nothing promotable - because collapsing them sends someone
// looking for a file they are sure they wrote.
func (sh *shell) promoteItems() []*fyne.MenuItem {
	g := sh.selected()
	switch {
	case g == nil || g.loop == nil:
		if len(sh.sessions) > 0 {
			return []*fyne.MenuItem{
				disabledItem("No session is showing"),
				disabledItem("The tab in front is not a conversation."),
			}
		}
		return []*fyne.MenuItem{disabledItem("No session is open")}
	case g.loop.LearnedRoots.StateDir == "":
		return []*fyne.MenuItem{disabledItem("This session has no learned-skill roots")}
	}

	learned := g.loop.LearnedRoots
	set := g.loop.SkillsSet()
	var items []*fyne.MenuItem

	candidates := set.Promotable(learned)
	if len(candidates) == 0 {
		items = append(items, disabledItem("Nothing to promote"))
		items = append(items, disabledItem("A learned skill is one a session wrote into"))
		items = append(items, disabledItem(learned.ProjectRoot()))
	} else {
		// The destination is one line rather than a tooltip per entry: it is the
		// same for every candidate, and fyne.MenuItem has no tooltip to put it in.
		// A human choosing from this list needs the target at least as much as the
		// name, because the whole point of the operation is which scope the file
		// ends up in.
		items = append(items, disabledItem("To: "+learned.Root()))
		// Sorted by name, not discovery order: this list is read by a human choosing
		// one, and Discover's order is precedence, which means nothing here.
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })
		for _, sk := range candidates {
			skill := sk
			items = append(items, fyne.NewMenuItem(skill.Name, func() { sh.promote(skill) }))
		}
	}

	// The archive is otherwise discoverable only from a startup notice nobody
	// re-reads, and a sweep that moves directories out of the catalog with no way to
	// see where they went looks exactly like deletion - which is the one thing
	// §7.10 Rule 3 promises it never is.
	archived := sh.archived(learned)
	if len(archived) > 0 {
		items = append(items, fyne.NewMenuItemSeparator())
		items = append(items, disabledItem(fmt.Sprintf("Archived (%d), never deleted", len(archived))))
		for _, a := range archived {
			items = append(items, disabledItem("  "+a))
		}
	}
	return items
}

// archived lists what sits in each learned root's own archive sibling, one entry per
// directory, already rendered as "name -> path".
//
// Entries are strings rather than a name-to-path map because a name is not unique here
// and the path is the point. The sweep walks shadowed entries too, so a project copy and
// a general copy of the same skill can both end up archived, in two different archive
// roots with the same final component. Keying by name printed one path twice and sent a
// human to move a file back from the wrong directory - the one action this listing exists
// to enable, since the archive is otherwise known only from a startup log line.
//
// A read failure is skipped rather than surfaced: this is a convenience listing under a
// count, and an error on a directory mini itself created is not worth a menu item.
func (sh *shell) archived(learned skills.Learned) []string {
	type entry struct{ name, path string }
	var found []entry
	for _, root := range []string{learned.Root(), learned.ProjectRoot()} {
		arch := skills.ArchivedRoot(root)
		if arch == "" {
			continue
		}
		entries, err := os.ReadDir(arch)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				found = append(found, entry{e.Name(), filepath.Join(arch, e.Name())})
			}
		}
	}
	// Name first, then path: two entries sharing a name sit adjacent, which is the only
	// way the listing reads as a collision rather than as a duplicated line.
	sort.Slice(found, func(i, j int) bool {
		if found[i].name != found[j].name {
			return found[i].name < found[j].name
		}
		return found[i].path < found[j].path
	})
	out := make([]string, 0, len(found))
	for _, f := range found {
		out = append(out, f.name+" \u2192 "+f.path)
	}
	return out
}

// promote moves one skill and reports what the package decided, in the package's own
// words. Notice is not paraphrased here because it carries the two facts a human cannot
// infer from a success message: where the file landed, and whether the promoted copy is
// still shadowed by a human skill at the new scope, which §7.10 Rule 1 guarantees and a
// menu that only said "done" would hide.
func (sh *shell) promote(sk *skills.Skill) {
	g := sh.selected()
	if g == nil || g.loop == nil {
		return
	}
	p, err := g.loop.SkillsSet().Promote(g.loop.LearnedRoots, sk.Name)
	if err != nil {
		g.v.noteLocal("promotion refused: " + err.Error())
		return
	}
	g.v.noteLocal(p.Notice())
	// The move changes which root the name resolves in, and precedence is a property
	// of the scan rather than of a field, so the menus are rebuilt from disk rather
	// than patched in memory.
	g.post(g.refreshSkillsMenu)
	sh.refreshMenus()
}
