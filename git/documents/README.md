# Documents on a branch

`documents.Branch` edits one folder of a repository on its own branch, without a working tree.

- `Create` cuts the branch from a base with the first commit.
- `Open` reads the folder at the branch's head, or at any commit, as an `fs.FS`. Close the snapshot after reading.
- `Save` commits on the commit that was read. A branch that moved since is `git.ErrBaseMoved`.
- `Merge` commits an edit made on an older commit, merging each file three ways. Edits to the same lines are a `*ConflictError` naming the files, and nothing is pushed. Each merge records the change in a `Document-Change` trailer, so repeating one that was already pushed returns its commit and changes nothing, even if it was reverted since.

Paths are relative to the folder, and a path that leaves it is `ErrOutsideFolder`. Only that is enforced here: decide who may save or merge before calling.
