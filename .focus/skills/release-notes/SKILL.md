---
name: release-notes
description: Writes release notes or a changelog entry from the commits since the last release. Use when: release notes, a changelog.
---

Release notes are for the people who use the project: say what changed for them, not for its developers.

1. **Find the range.** Run `git describe --tags --abbrev=0` for the last tag; the range is from there to `HEAD`, unless the user names versions. With no tags, ask the user where to start.
2. **Read the commits** with `git log <tag>..HEAD --no-merges --format='%h %s%n%b'`. For an unclear one, look at `git show --stat <hash>`.
3. **Read the existing CHANGELOG** or earlier notes, if any, and follow their format.
4. **Write the notes** with this skeleton, leaving out empty groups. Each entry is one line a user understands: what they can now do, or what no longer goes wrong. Merge commits that make one change, and leave out refactors, tests and CI unless users notice them.

   ```
   ## [Version]
   ### Breaking changes
   - What changed, and what users must do.
   ### New
   ### Improved
   ### Fixed
   ### Security
   ```

5. **Show the notes** to the user. Add them to the CHANGELOG only if they ask.

Done when: the notes are shown, and saved only if the user asked.
