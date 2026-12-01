# Migrations

A database's version is the number of files applied, in name order. So a
new file must sort after every file already released, and two pull requests
must not both add "the next" number.

Reserved for the redesign (docs/design/v2-non-technical.md, section 4.1):

| File | Added by |
|---|---|
| `015-snapshots.sql` | PR 1b |

`012-delete-carry.sql` is on `main` already (#102). `013-step-saves.sql`
(#132) and `014-delete-heads.sql` (#128) took the next numbers; the
redesign's snapshots file follows them.
