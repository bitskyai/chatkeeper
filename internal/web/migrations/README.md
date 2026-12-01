# Migrations

A database's version is the number of files applied, in name order. So a
new file must sort after every file already released, and two pull requests
must not both add "the next" number.

Reserved for the redesign (docs/design/v2-non-technical.md, section 4.1):

| File | Added by |
|---|---|
| `013-snapshots.sql` | PR 1b (not used: it shipped without a migration) |

`013-delete-epoch-clock.sql` took the number instead, so `014` is the next
one.
