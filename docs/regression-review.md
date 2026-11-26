# Regression review: 0.49.0 / 0.50.0 / 0.51.0

Reviewed against Git HEAD `3796d7a` (0.49.0), the installed 0.50.0 image,
and the uncommitted quality-management source. The pending media-property
validation fix labelled 0.50.1 was preserved and included in 0.51.0. No unrelated
working-tree changes were discarded. No production data migration is required.

## Findings and changes

| Area | Earlier behaviour / cause | 0.51.0 behaviour |
| --- | --- | --- |
| Ordinary updates | 0.49 retained intentionally cleared fields; 0.50 inferred template defaults/inheritance again during a later rename | Only creation or explicit audit repair augments missing values. Updates validate but preserve intentional blanks. |
| Markdown verification | 0.50 compared literal exported text, reporting failure after a successful write with normalized whitespace | Compare export-normalized whitespace while retaining formatting/content and fenced code whitespace checks. |
| Template selection | Automatic selection introduced in 0.50; explicit, policy, native default, then sole active template; ambiguity/staleness stops writes | Selection retained; explicit reference-list replacement/clear and emoji/file override checked after native template merging. At most one corrective property PATCH on creation. |
| Custom property constraints | 0.50 searched `type == ot-relation`, missing real custom relation definitions | Search actual relation layout; enforce native read-only, cardinality and allowed object types. |
| Property restriction tools | No read/set tools in available Git history; REST v1 does not expose the field | Two additive tools read/preview/set native `relationFormatObjectTypes`, close/reopen and verify. No existing values migrated. |
| Query source | Wrong `BlockDataviewSetSource` RPC since query-source tooling in 0.25 (`9165455`); local `setOf` could revert despite success | Durable `ObjectSetSource`; saved views/columns restored and verified after reopen. |
| View preservation | Source rebuild resets column widths/visibility, date formatting and other native metadata; only two creation defaults were restored | Preserve complete native view and relation protobufs. Conflicting creation defaults require an explicit decision before writing. |
| Hidden columns | Explicit `visible:false` was forced true, reproducible in both 0.49 and 0.50 | Honour requested false; retain unspecified widths, date/time/formula/alignment settings. |
| Embedded views | Independent presentation copied from the query; standalone edits do not propagate automatically | Native semantics retained; descriptions explain explicit refresh using the existing embedded block ID. |
| Type properties / table columns | Adding a recommended property does not automatically add a visible saved-view column | Explicit column updates are verified. No automatic workspace-wide view rewrite. |
| Icons | Simple type renames/view edits preserved tested emoji icons. Old verification checked icon format only; REST omits type image icons | Verify actual native emoji/file value, preserve omitted native icon state on type updates; supplement type image readback. The reported GUI icon loss was not universally reproduced. |
| Backlinks | Archive is soft delete; outgoing links remain, so raw backlinks can retain archived sources | Document native behaviour; do not strip links or permanently delete pages automatically. |
| Batch outcomes | Some native/schema wrappers counted nil-error results with explicit verification failure as success | Treat `updated:false`, `verified:false` or `icon_applied:false` as failures. |

Public API reference: [update property, version 2025-11-08](https://developers.anytype.io/docs/reference/2025-11-08/update-property/).
The installed heart source establishes the native RPC behaviour above; the
MCP keeps public REST version 2025-11-08 and existing tool names/parameters.

## Regression tests

`livetest/regression_review.py --command '<candidate MCP command>' --space SPACE_ID --require-pass`
creates a unique fixture only in a space whose name starts with
`MCP Regression Tests`. It tracks all created objects, properties, types and
templates and archives them on exit. Never select a production space.
`--keep-fixture --fixture-file PATH` is available for diagnosis.

The candidate passed 22 live checks: automatic template/default, explicit
reference replacement/clear, duplicate blocking, explicit same-format icon
override, cleared-field preservation, icon/body preservation, emoji value,
restriction preview/persistence/enforcement/clear, hidden column, durable query
source, column preservation, embedded presentation/refresh, type icon,
separate type/view schema, explicit new column, query icon and archived backlink.
0.50 reproduced false Markdown failure, template default refilling, forced
visible columns, source reversion and column reset. 0.49 retained cleared values
but reproduced visibility/column-reset bugs; source reversion was intermittent.
Automatic templates were absent in 0.49 as expected, not a regression.

Go tests cover three unrelated schema fixtures, ambiguous/stale templates,
four independent reference roles, conflicting/explicit inheritance, duplicate
scope, requested versus omitted state, native constraint discovery, native
column field preservation and batch verification. No runtime rule contains
workspace/type/property names from a user data model.

## Limits and open observations

- Post-write verification catches immediate persistence/readback errors. It
  cannot prevent a later external edit or provide distributed transactions;
  heart/REST v1 has no compare-and-swap across these operations.
- Native constraints and saved state can be verified here; the desktop/mobile
  picker's own cached presentation requires a separate client observation if
  it still offers objects outside an already stored restriction.
- No arbitrary archived link cleanup, view harmonization, content replacement,
  automatic duplicate merge or permanent deletion is inferred.
- Generic block editing, importing, duplicating and undo retain native
  semantics and are not all routed through compact object QM. Use explicit
  audit when those operations affect object quality.
- Recommended properties are optional. A required field needs workspace policy;
  selecting a template does not make every shown property mandatory.
- Native TemplateCreateFromObject deliberately clears visible property values;
  set intended template defaults explicitly afterwards. Body/icon structure is
  retained. This predates the QM change.
