"""
Markdown export for timedb vt.relatives identity view.
"""

from jql import jql_pb2
from timedb import schema, client_utils


def _pluralize(word):
    if word.endswith("es"):
        return word
    if word.endswith("y") and len(word) > 2 and word[-2] not in "aeou":
        return word[:-1] + "ies"
    if word.endswith("is"):
        return word[:-2] + "es"
    if word.endswith("s") or word.endswith("h"):
        return word + "es"
    return word + "s"


def _get_grouped_relation(request):
    for grouping in request.group_by.groupings:
        if grouping.field == "Relation":
            return grouping.selected
    return None


def _is_bulleted_list(entries):
    """
    Determine display style for a multiton attribute's entries.

    Returns True for a bulleted list, False for named sections.

    Dead giveaways (checked first):
    - Any entry with "  * " sub-bullets → bulleted list
    - Any entry with "  - " sub-hyphens → named sections

    Fallback heuristic: any multi-line or long entry → named sections,
    otherwise bulleted list.
    """
    for entry in entries:
        if "  * " in entry:
            return True
        if "  - " in entry:
            return False
    for entry in entries:
        if "\n" in entry:
            return False
        if len(entry) > 100:
            return False
    return True


def _format_as_bullets(entries):
    parts = []
    for entry in entries:
        if entry.startswith("```"):
            # A fence can't open on a bullet's first line, so give the entry
            # (e.g. a diagram) its own block between the surrounding bullets
            parts.append(f"\n{entry}\n")
        else:
            parts.append(f"* {entry}")
    return "\n".join(parts)


def _format_as_named_sections(entries):
    parts = []
    for entry in entries:
        title, _, body = entry.partition("\n")
        title = title.strip()
        if title.startswith("```"):
            # The entry starts with a code block (e.g. a diagram) so has no title
            parts.append(entry)
            continue
        if not title.startswith("### "):
            title = f"### {title}"
        parts.append(title)
        if body:
            parts.append(body)
    return "\n".join(parts)


def _table_cell(entry, link_items):
    """Text for a vt.relatives entry in a markdown table cell. When link_items is
    set, entries that reference a noun or task are emitted as @{table pk}
    references so a renderer can turn them into links."""
    if link_items and entry.link:
        table = entry.link.split(" ", 1)[0]
        if table in (schema.Tables.Nouns, schema.Tables.Tasks):
            return f"@{{{entry.link}}}"
    # Pipes would end the cell and newlines the row
    text = entry.display_value or entry.formatted
    return text.replace("|", "\\|").replace("\n", " ")


def _table_lines(dbms, request, link_items=False):
    """Lists all rows for a vt.relatives request and returns them as the lines
    of a markdown table."""
    request.limit = 0
    response = dbms.ListRows(request)
    _, cmap = client_utils.list_rows_meta(response)

    cols = [
        col for col in response.columns
        if not col.name.startswith("_")
    ]
    headers = [col.display_value or col.name for col in cols]
    col_indices = [cmap[col.name] for col in cols]

    lines = []
    lines.append("| " + " | ".join(headers) + " |")
    lines.append("| " + " | ".join("---" for _ in headers) + " |")
    for row in response.rows:
        cells = [_table_cell(row.entries[i], link_items) for i in col_indices]
        lines.append("| " + " | ".join(cells) + " |")
    return lines


def _generate_table_markdown(dbms, request, relation, link_items=False):
    item_full_pk = client_utils.selected_target(request)
    _, pk = item_full_pk.split(" ", 1)
    markdown = f"# {pk} — {relation}\n\n"
    markdown += "\n".join(_table_lines(dbms, request, link_items)) + "\n"
    return markdown


def _relations(dbms, item_full_pk):
    """Returns the distinct values of Relation across item_full_pk's vt.relatives
    rows. The grouping counts cover every row regardless of which relation is
    selected, so a single (limited) request is enough."""
    request = relatives_request(item_full_pk)
    request.limit = 1
    response = dbms.ListRows(request)
    for grouping in response.groupings:
        if grouping.field == "Relation":
            # Rows without a relation can't be selected on their own
            return sorted(value for value in grouping.values if value)
    return []


def generate_relatives_markdown(dbms, item_full_pk, link_items=False):
    """
    Markdown for a "Relatives" section with one table per Relation, each
    holding exactly the vt.relatives rows for that relation. Returns "" when
    the item has no relatives.
    """
    relations = _relations(dbms, item_full_pk)
    if not relations:
        return ""
    parts = ["## Relatives"]
    for relation in relations:
        request = relatives_request(item_full_pk, relation)
        parts.append(f"### {relation}")
        parts.append("\n".join(_table_lines(dbms, request, link_items)))
    return "\n\n".join(parts) + "\n"


def _generate_identity_markdown(dbms, item_full_pk):
    fields, _ = client_utils.get_fields_for_items(dbms, "", [item_full_pk])
    item_fields = fields[item_full_pk]

    singletons = {}
    multitons = {}

    for attr, values in item_fields.items():
        if not values:
            continue
        # Multi-line values (e.g. those with diagrams or code blocks) can't be
        # rendered in a table cell so get their own section
        if len(values) == 1 and not values[0].startswith("### ") and "\n" not in values[0]:
            singletons[attr] = values[0]
        else:
            multitons[attr] = values

    _, pk = item_full_pk.split(" ", 1)
    markdown = f"# {pk}\n\n"

    if singletons:
        headers = sorted(singletons.keys())
        markdown += "| " + " | ".join(f"**{h}**" for h in headers) + " |\n"
        markdown += "| " + " | ".join("---" for _ in headers) + " |\n"
        markdown += "| " + " | ".join(str(singletons[h]) for h in headers) + " |\n"

    for attr in sorted(multitons.keys()):
        values = multitons[attr]
        plural = _pluralize(attr)
        markdown += f"\n## {plural} ({len(values)})\n"
        if _is_bulleted_list(values):
            markdown += _format_as_bullets(values)
        else:
            markdown += _format_as_named_sections(values)
        markdown += "\n"

    return markdown


def relatives_request(item_full_pk, relation=schema.Values.RelationIdentity):
    """
    Build the vt.relatives request for item_full_pk (e.g. "nouns Foo") broken
    down by the given relation, as the jql UI would when viewing that item.
    """
    return jql_pb2.ListRowsRequest(
        table=schema.Tables.Relatives,
        conditions=[
            jql_pb2.Condition(requires=[
                jql_pb2.Filter(
                    column='-> Item',
                    equal_match=jql_pb2.EqualMatch(value=item_full_pk),
                ),
            ]),
        ],
        group_by=jql_pb2.GroupBy(groupings=[
            jql_pb2.RequestedGrouping(field="Relation", selected=relation),
        ]),
    )


def generate_markdown(iface, link_items=False):
    """
    Generate markdown from a macro handle whose view is vt.relatives
    grouped by Relation=w/ Identity.
    """
    return generate_markdown_for_request(iface.get_dbms(), iface.get_request(),
                                         link_items)


def generate_markdown_for_request(dbms, request, link_items=False):
    """
    Generate markdown for a vt.relatives request grouped by Relation. With
    link_items, table cells referencing nouns or tasks are emitted as @{...}
    references so they can be turned into links.
    """
    if request.table != schema.Tables.Relatives:
        raise ValueError(
            f"Only works on vt.relatives table, got: {request.table!r}")

    relation = _get_grouped_relation(request)
    if relation is None:
        raise ValueError("View must be grouped by Relation")

    item_full_pk = client_utils.selected_target(request)
    if item_full_pk is None:
        raise ValueError("Could not determine target item from request")

    # An empty string value means we are grouping by relation but we haven't
    # yet switched our selection. Default to showing the "w/ Identity" relation
    # in this case
    if relation in [schema.Values.RelationIdentity, ""]:
        return _generate_identity_markdown(dbms, item_full_pk)

    return _generate_table_markdown(dbms, request, relation, link_items)
