# Universal quality management

Version 0.50.0 introduced a reusable `quality` package, called by the existing compact
create, single-update, batch-update and native `objects-modify-property` paths.
The package operates on Anytype's own REST objects, properties, types and
templates. The adapter in `quality_tools.go` supplies transport and the native
metadata omitted by REST. There is no object database, schema registry, model
prompt, workspace name, application type or domain-specific property rule.

## What the installed API provides

This server uses REST v1, version **2025-11-08**, and anytype-heart **0.50.8**.
The public API documents [creation with type and template](https://developers.anytype.io/docs/reference/2025-11-08/create-object/)
and [reading a type](https://developers.anytype.io/docs/reference/2025-11-08/get-type/).
Do not infer v1 behaviour from the newer v2 pre-release.

The installed Go definitions and live reads establish the limits:

- `apimodel.Property` carries id, key, name and format. It has no public required
  flag, read-only flag, cardinality or allowed object types. A type's recommended
  properties are **optional**, not requirements. Rules may declare requirements.
- Native type details hold `defaultTemplateId`; an object's `sourceObject`
  records its source template. These are not represented in REST's type/object
  metadata. They are read using ObjectShow, never stored separately.
- Native property definitions and the shipped relation bundle provide read-only,
  max-count and allowed object-type constraints. Key translation reuses the
  server's existing relation key map.
- REST reports every file layout (file, image, audio, video, pdf) as `layout:
  "basic"`. A `files` property therefore checks the linked object's type key
  (`file`, `image`, `audio`, `video`; PDFs are `file`). Up to 0.50.0 it checked
  the layout and refused real files (the pending 0.50.1 fix is included in 0.51.0).
- `list-properties` reports only the relations the space index holds. Bundled
  relations exist in every space anyway, and the native write path resolves them
  (`starred`, for instance). Since 0.51.1 `objects-modify-property` hands their
  bundle definition (format, read-only, cardinality, allowed types) to the quality
  layer, which validates them like any property. REST does not read them back,
  so their post-write check is the native one. 0.50.0 and 0.51.0 refused them as
  unknown.
- Removing an icon (`icon: null` or an empty emoji/file) is a requested change.
  0.51.0 handed the plan's own body to the write path, which drops `icon` for a
  removal, so verification reported "unrequested stored state changed" after a
  successful removal. Since 0.51.1 the write path gets a copy.
- An object-type restriction only counts with types that exist in the workspace.
  A bundled relation can point at a type the space never installed (or one that
  was deleted); 0.51.0 then refused every link although heart enforces nothing.
  Since 0.51.1 such a restriction yields a `stale_type_restriction` warning;
  fix it with `property-set-object-types`. Restrictions that resolve stay strict.
- Views' REST filter values are lossy. Audit uses existing InspectDataview and
  AnnotateAPIKeys over gRPC, including embedded dataview blocks.
- Anytype has no transaction/CAS endpoint covering these writes, no universal
  parent relation, and no cross-client uniqueness constraint for arbitrary
  names. Concurrent external writers can still race a preflight. See below.

## Write behaviour

1. Load fresh, paginated workspace properties/types, then the selected full type.
   Pagination must finish; more than 10,000 schema or duplicate-scan rows,
   inconsistent pagination, missing schema or failed native reads stop the write.
2. On creation choose the caller's template, workspace policy's template,
   Anytype's native type default, or the only active template, in that order.
   Multiple templates without a preference require clarification. A stale
   reference is never silently replaced. Existing objects retain their own
   source template. Since 0.51.0 ordinary updates neither reapply the template nor
   refill missing properties using its defaults or inheritance. Only creation
   and explicit audit repair augment values. Required fields still validate.
3. Preserve explicit values, including empty strings, empty lists, false and
   zero. Keep existing non-empty values. Follow actual writable object links and
   supplied `quality_context` IDs one hop to inherit matching object/select/tag
   properties recommended by the destination type/template, only if the sources
   agree. Different list order is equivalent. Do not union conflicting values.
   Scalar inheritance needs a configured mapping; a shared deadline or number
   alone is not enough evidence. Per-type `auto_inherit:false` disables inference.
4. Fallbacks are workspace defaults over template defaults. Conditional rules
   then supply missing defaults/requirements. Every generated value is validated
   just like an explicit value. No current date, person, status or arbitrary
   unknown value is invented.
5. Validate format, typed input field, active tags, object/file links, native
   read-only/cardinality/type constraints and required/conditional properties.
   Existing explicit values win over conflicting inheritance, with a warning.
   Valid workspace properties outside the type remain valid local properties.
6. Before creation scan existing objects in this workspace and type. Default
   identity is the normalized exact name (case and whitespace). Optional
   `duplicate_keys` replace name identity with a compound property identity.
   Candidates block creation and identify objects the model can update/link.
   There is no automatic merge or content replacement. Similar but nonidentical
   names are not proof of a duplicate.
7. Write once, close/reopen the native object and independently reread stored
   fields and properties. Require two matching reads, separated by 200 ms,
   within four attempts. Verification retries **never repeat the write**.
   Anytype may merge template list defaults despite explicit replacement values;
   creation makes at most one corrective PATCH of validated expected properties
   before final verification. Explicit emoji/file icon overrides are likewise
   checked by value in native metadata and corrected if necessary.
   Creation from a template additionally checks native provenance and block
   hierarchy/kinds/styles and relation bindings, excluding Anytype’s managed
   title/description header, unless the caller supplied its own body. Native
   template placeholders/self-references are left to Anytype and their generated
   values are validated after creation; repairs never invent a new historical
   creation context. Explicit body
   and markdown writes allow harmless export whitespace normalization; content,
   formatting markers and fenced code whitespace still compare. Omitted
   properties, name, body, type and native icon state are checked for unintended loss.

`quality-plan` performs these checks without writing and returns a prepared
body, automatic additions and targeted `clarifications`. Existing write tools
run the checks themselves, regardless of the model, before writing.

Existing tool names and parameters remain. `quality_context` is optional at the
single/batch-call level and per batch item. Results add a `quality` field even
when compact object properties are omitted. A rejected write has
`status: needs_clarification`, `written:false`, and structured issue codes and
candidate values/IDs. Batch results retain existing counts and per-item errors.

A failed readback preserves the created object's ID and `created:true`, while
counting it as a failed result; updates return `updated:false`. **Inspect/update
that ID; do not repeat creation.** Icon checks and native bulk verification
remain in place. Native add/remove remains native, rather than replacing a
concurrent list with a read/merge/write operation. Bulk preflight checks every
object's own type before the first mutation; ordinary bulk updates do not add defaults or inheritance.

Content/block editing, imports, duplicating objects, URL ingestion, query
creation, schema editing, covers, undo and version restore keep their native
semantics. They are not rewritten as compact create/update calls. Run
`quality-audit` after these operations when they may have changed quality.
The current automatic boundary is also listed by `server-info`; it is not a
claim that the engine controls writes from the GUI or another client.

## Workspace policies

Optional JSON policy: **`.mcp-quality.json` next to the shared `in` and `out`
directories** (normally `/data/.mcp-quality.json` inside the container). The
existing persistent data volume is enough; no launcher change is necessary.
Alternatively set `ANYTYPE_QUALITY_CONFIG` to a mounted file. Missing optional
policy means native behaviour; a configured but invalid/unreadable file stops
writes. Changes are picked up at the next operation without a restart. Write
policy files atomically and keep them out of public source control.

Only extra policy is stored here, never copies of the workspace schema.
Use actual workspace IDs, type/property keys and template/tag/object IDs read
from Anytype. The following uses invented placeholders:

```json
{
  "spaces": {
    "SPACE_ID": {
      "types": {
        "TYPE_KEY": {
          "template_id": "TEMPLATE_ID",
          "required": ["PROPERTY_KEY"],
          "defaults": [{"key": "FLAG_PROPERTY_KEY", "checkbox": false}],
          "auto_inherit": true,
          "inherit": [{
            "property": "TARGET_PROPERTY_KEY",
            "via": "PARENT_PROPERTY_KEY",
            "source": "SOURCE_PROPERTY_KEY"
          }],
          "conditions": [{
            "property": "FLAG_PROPERTY_KEY", "equals": true,
            "required": ["ANOTHER_PROPERTY_KEY"],
            "defaults": []
          }],
          "duplicate_keys": ["IDENTITY_PROPERTY_KEY"]
        }
      },
      "views": [{
        "object_id": "LIST_OBJECT_ID",
        "block_id": "DATAVIEW_BLOCK_ID",
        "view_id": "VIEW_ID",
        "expected": {"layout": "table", "hide_icon": false}
      }]
    }
  }
}
```

Omit `via` to use the supplied context objects for an explicit inheritance
mapping. Omit `source` when it is the same property key as the target. Native
object/tag reference properties can be inferred without a mapping; scalars are
never inferred automatically. Defaults use the same typed property links as
the existing create/update API, with tag/object IDs rather than names.

`views.expected` is a subset of the existing `query-inspect` representation.
Each view's policy is independent; a table and a board remain different views.
A discrepancy requires a decision, never automatic replacement of a view.

## Audit and repair

`quality-audit(space_id, mode="dry_run")` inspects 20 objects by default, up to
100 per call, with `next_offset`/`has_more` for continuation. Explicit
`object_ids` restrict the audit to at most 100 chosen objects. Call it for each
workspace returned by `list-spaces`; no global policy is imposed across them.
The report distinguishes empty recommended properties, required-field issues,
invalid/stale references, unambiguous proposed additions, stale source templates,
view-column/filter/sort/group/cover references, missing kanban grouping, stale
view templates and configured view deviations. It does not declare a different
view layout erroneous without an explicit expectation.

`mode="repair"` fills only missing unambiguous values when the object has no
blocking property/template issues. It compares the stored values/body/type before repair, ignoring property
ordering and derived read metadata, and
uses the same update boundary and post-write verification. A second run is a
no-op. Unknown links, old templates, competing inheritance, duplicate objects
and view differences stay decisions: no deletion, relinking, merging or page
body replacement is inferred. A reported view issue does not prevent an
independent safe property addition. `complete` means that this scan page has
no more pages or read errors; inspect the issue lists for data-quality findings.

Repairs cannot exclude a GUI write that occurs *between* the last comparison
and the PATCH: REST v1 provides no compare-and-swap. Run repairs while edits
are quiet; failed verification reports the actual result without attempting
an automatic rollback that could overwrite someone else's work. Multi-object
batches are not atomic; completed item results remain visible if later items
fail.

## Verification and operation

- `go test ./...` includes three deliberately different schema fixtures,
  template ambiguity/default/staleness, automatic and mapped inheritance,
  explicit clears/false/zero, conditional rules, format and native constraints,
  duplicate isolation, readback mismatches, structured batch clarification,
  dry-run/repair/idempotence, configuration failures and view policy checks.
- `livetest/quality_probe.py --binary '<candidate command>' --space SPACE:TYPE`
  repeats read-only planning and sampled audits against live workspaces.
  `--write-probes` additionally creates run-marked objects, verifies template
  structure, detects duplicates, performs single/batch/native updates and checks
  repair idempotence. Only tracked IDs from this run are archived on cleanup.
  Existing schemas, templates, views and objects are not changed by these tests.
  `--repair-default-probe` exercises a real missing-property repair using a
  candidate-only policy with a description default of `quality repair default`;
  it checks dry-run, saved value and idempotence on the temporary objects.
- Build/test with bounded parallelism on a shared server, e.g.
  `GOMAXPROCS=2 go test -p 2 ./...`. No language model is involved.
- `deploy.py` tests, builds a static binary, snapshots source and the previous
  image, prepares a candidate image and atomically replaces the image tag when
  explicitly invoked with `--publish`. It can restart the specified tunnel
  service and reads its health endpoint back. Existing MCP sessions keep their
  old process until reconnected. The call-log proxy remains in the launcher;
  new tools carry read-only/destructive/open-world annotations.
- After deployment, refresh the connector in ChatGPT and open a new chat to
  pick up the current tools and the additive schema fields.

## Native constraints and saved views (0.51.0)

`property-get-object-types` reads `relationFormatObjectTypes` and resolves native
references to actual type IDs in that workspace. `property-set-object-types`
previews by default; `apply:true` replaces only that metadata. An explicit empty
array removes the restriction. Cross-workspace IDs, archived types, non-object
properties and read-only system definitions are rejected. The property is
closed/reopened and its saved restriction plus unrelated name/key/format/icon
are checked. Existing object values are not migrated. The REST
[property update endpoint](https://developers.anytype.io/docs/reference/2025-11-08/update-property/)
does not expose these restrictions; the tools use the installed heart RPC.

Custom constraint discovery uses actual relation objects (`resolvedLayout`),
not the ineffective `type == ot-relation` filter. Thus native restrictions now
also apply to QM property validation.

`query-set-source` uses durable `ObjectSetSource`, preserves complete native
view metadata and existing column order/visibility/widths, then closes/reopens
and verifies. A conflicting creation default requires an explicit decision
before changing source. `query-view-update` preserves unspecified native fields,
honours `visible:false`, and verifies after reopening. Changing a type's
recommended properties does not automatically change saved-view columns.
Embedded queries have independent presentation; refresh a chosen embedding
explicitly with `block-embed-query` and its existing block ID.

`update-type` checks omitted metadata and native icon state. Batch operations
count explicit verification failures as failures, even when the underlying API
returned success. Archiving keeps outgoing links and can therefore leave raw
backlinks; this is native soft-delete behaviour, not an instruction to remove
links or permanently delete pages. See [regression review](regression-review.md).
