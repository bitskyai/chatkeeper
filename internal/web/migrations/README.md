# Migrations

A database's version is the number of files applied, in name order. So a
new file must sort after every file already released, and two pull requests
must not both add "the next" number.

Reserved for the redesign (docs/design/v2-non-technical.md, section 4.1):

| File | Added by |
|---|---|
| `012-delete-carry.sql` | PR 4 |
| `013-snapshots.sql` | PR 1b |

`012` has to be on `main` before `013`: a database that applied `013` first
would count twelve files and never run `012`.
