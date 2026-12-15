# Checkpoint report: {{branch}}, {{date}}

- Reason: {{reason}}
- Status: {{status}}
- Maintainer: {{maintainer}}
- Base: {{base}}
- Preview: {{preview}}
- Included PRs: {{included_prs}}

## Validation

- Tree diff vs `dev` after sorting: {{tree_check}}
- `verify-rebase`: {{verify_rebase}}
- Build check: {{build_check}}
- Tests: {{tests}}
- API upstream check: {{api_upstream_check}}

## Absorbed by upstream

| Change | Previous fork commit | Changes in upstream | Final verdict |
| :--- | :--- | :--- | :--- |
{{absorbed}}

## Dropped by decision

| Change | Previous fork commit | Reason |
| :--- | :--- | :--- |
{{dropped}}

## Carried Over

| Change | Previous fork commit | Commit | Maintainer | Action needed | Validation |
| :--- | :--- | :--- | :--- | :--- | :--- |
{{carried}}

## API Changes

{{api_changes_digests}}
| Type | Summary | Target | Origin | Final verdict |
| :--- | :--- | :--- | :--- | :--- |
{{api_changes}}

## Active stack

| Commit(s) | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
{{active_stack}}

## Additional Notes

{{notes}}
