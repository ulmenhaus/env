import ast
import collections
import datetime
import json

from datetime import datetime, timedelta

from jql import jql_pb2
from timedb import schema
from timedb.pks import pk_for_assertion
from timedb.client_utils import (
    format_attrs,
    get_fields_for_items_by_pk,
    get_primary,
    is_foreign,
    link_attrs,
    list_rows_meta,
    parse_foreign,
    parse_full_pk,
    present_attrs,
    strip_foreign_noun,
)

ALIAS_MODIFIER = 'alias of'

STATUS_VALUES = ["Ready", "Done", "Elided", "Failed"]

_STATUS_COLORS = {
    "Awaiting": "\033[33m",
    "Ready":    "\033[34m",
    "Done":     "\033[32m",
    "Elided":   "\033[31m",
    "Failed":   "\033[31m",
}
_ANSI_RESET = "\033[0m"
_ANSI_BOLD = "\033[1m"


def colorize_status(status):
    color = _STATUS_COLORS.get(status, "")
    return f"{color}{status}{_ANSI_RESET}" if color else status


def apply_request_parameters(rows, request):
    if len(request.conditions) > 1:
        raise ValueError("Multiple conditions not yet supported")

    if len(request.conditions) == 1:
        filter_row = lambda row: all(
            _filter_matches(row, f) for f in request.conditions[0].requires)
        rows = list(filter(filter_row, rows))

    # Rows whose order_by value parses as a number are sorted numerically
    # (so e.g. -20 correctly sorts before -5). Rows that don't parse (blank
    # or otherwise non-numeric) are always placed after the numeric ones,
    # regardless of sort direction, and sorted lexicographically among
    # themselves.
    numeric_rows = []
    other_rows = []
    for row in rows:
        value = _numeric_sort_value(row.get(request.order_by, row["_pk"]))
        if value is None:
            other_rows.append(row)
        else:
            numeric_rows.append((value, row))
    numeric_rows.sort(key=lambda pair: pair[0], reverse=request.dec)
    other_rows.sort(
        key=lambda row: present_attrs(row.get(request.order_by, row["_pk"])),
        reverse=request.dec)
    return [row for _, row in numeric_rows] + other_rows


def apply_request_limits(rows, request):
    limit = request.limit if request.limit else len(rows)
    return rows[request.offset:request.offset + limit]


def apply_grouping(rows, request):
    if not (request.group_by and request.group_by.groupings):
        return rows, []
    # Break up rows by groupings, narrowing the rows with each grouping so
    # that defaults for later groupings are chosen among the rows that remain
    groupings = []
    for requested in request.group_by.groupings:
        field = requested.field
        selected = requested.selected
        if not selected:
            # Select a default value if none is provided. Not every row
            # necessarily has the field (e.g. heterogeneous virtual tables).
            selected = next(
                (row[field][0] for row in rows if row.get(field)), "")
        values = dict(
            collections.Counter(
                map(lambda row: row[field][0]
                    if row.get(field, []) else "", rows)))
        if selected not in values and values:
            selected = min(values)
        display_values = {
            value: display
            for value, display in (
                (value, present_attrs([value])) for value in values)
            if display != value
        }
        grouping = jql_pb2.Grouping(
            field=field,
            selected=selected,
            values=values,
            display_values=display_values,
        )
        rows = [row for row in rows if selected in row.get(field, [])]
        groupings.append(grouping)
    return rows, groupings


def gather_max_lens(rows, base_cols=()):
    all_keys = set(base_cols).union(*(row.keys() for row in rows))
    max_lens = {k: 0 for k in all_keys}
    for row in rows:
        for k, v in row.items():
            max_lens[k] = max(max_lens[k], len(present_attrs(v)))
    return max_lens


# Column names jql's UI uses for a filter that searches every field ("?" in jql). The
# filter starts with an empty column and switches to "Any field" once the user types.
_ALL_FIELDS_COLUMNS = ("", "Any field")


def _filter_matches(row, f):
    match_type = f.WhichOneof('match')
    if match_type == 'equal_match':
        values = row[f.column] if row[f.column] else [""]
        return (f.equal_match.value in values) ^ f.negated
    elif match_type == 'contains_match':
        query = f.contains_match.value.lower()
        if f.column in _ALL_FIELDS_COLUMNS:
            # Search across every user-visible field, matching if any contain the query
            matches = any(
                query in "\n".join(values).lower()
                for field, values in row.items()
                if not field.startswith("_"))
        else:
            matches = query in "\n".join(row.get(f.column, "")).lower()
        return matches ^ f.negated
    elif match_type == 'in_match':
        values = row[f.column] if row[f.column] else [""]
        return bool(set(f.in_match.values) & set(values))
    elif match_type in ('less_than_match', 'greather_than_match'):
        bound = getattr(f, match_type).value
        value = format_attrs(row.get(f.column, []))
        bound_num, value_num = _number_or_none(bound), _number_or_none(value)
        if bound_num is not None:
            # A numeric bound only compares with numeric values (so e.g.
            # blanks aren't less than every number)
            if value_num is None:
                return False
            bound, value = bound_num, value_num
        matches = value < bound if match_type == 'less_than_match' else value > bound
        return matches ^ f.negated
    else:
        raise ValueError("Unknown filter type", match_type)


def _number_or_none(value):
    try:
        return float(value)
    except ValueError:
        return None


def _numeric_sort_value(attrs):
    as_shown = present_attrs(attrs)
    numeric_part = as_shown.split(" ")[0].split("%")[0].replace(",", "")
    try:
        return int(numeric_part)
    except ValueError:
        return None


def _mapping_to_row(mapping, fields, display_overrides=None, bold=False):
    display_overrides = display_overrides or {}
    entries = []
    for field in fields:
        attrs = mapping.get(field, [])
        formatted = format_attrs(attrs)
        display_value = present_attrs(attrs)
        if field in display_overrides and formatted:
            display_value = display_overrides[field](formatted)
        if bold and display_value:
            # Any reset in the value (e.g. from a colorized status) ends the
            # bold so it's restored after each one
            display_value = _ANSI_BOLD + display_value.replace(
                _ANSI_RESET, _ANSI_RESET + _ANSI_BOLD) + _ANSI_RESET
        entries.append(jql_pb2.Entry(
            formatted=formatted,
            display_value=display_value,
            link=link_attrs(attrs),
        ))
    return jql_pb2.Row(entries=entries)


def _fields_to_columns(fields,
                       type_of=None,
                       values=None,
                       max_lens=None,
                       client=None,
                       foreign_tables=None):
    type_of = type_of or {}
    foreign_tables = foreign_tables or {}
    values = values or {}
    max_lens = max_lens or {}
    display_values = collections.defaultdict(str)
    foreign_ref_columns = {
        parse_foreign(field)[1]: field
        for field in fields
        if is_foreign(field) and parse_foreign(field)[0] == schema.Tables.Nouns
    }
    if client is not None and foreign_ref_columns:
        nouns_request = jql_pb2.ListRowsRequest(
            table=schema.Tables.Nouns,
            conditions=[
                jql_pb2.Condition(requires=[
                    jql_pb2.Filter(
                        column=schema.Fields.Identifier,
                        in_match=jql_pb2.InMatch(
                            values=list(foreign_ref_columns.keys())),
                    ),
                ], )
            ],
        )
        nouns_response = client.ListRows(nouns_request)
        primary, cmap = list_rows_meta(nouns_response)
        for row in nouns_response.rows:
            row_primary = row.entries[primary].formatted
            row_short = row.entries[cmap[schema.Fields.Description]].formatted
            display_values[foreign_ref_columns[row_primary]] = row_short
    local_max_lens = dict(max_lens)
    for field in fields:
        display_value = display_values[field] or field
        if len(display_value) > local_max_lens.get(field, 10):
            local_max_lens[field] = len(display_value)
    return [
        jql_pb2.Column(
            name=field,
            type=type_of.get(field, jql_pb2.EntryType.STRING),
            values=values.get(field, []),
            max_length=local_max_lens.get(field, 10),
            display_value=display_values[field],
            foreign_table=foreign_tables.get(field, ""),
            # TODO we probably don't need each caller to provide a _pk field
            # and instead can use the key in the provieded dict as _pk
            primary=field == '_pk') for field in fields
    ]


def list_rows(
    table_name,
    rows,
    request,
    values=None,
    allow_foreign=True,
    client=None,
    hide_grouping_fields=False,
    display_overrides=None,
    field_order=None,
    default_order_by=None,
    foreign_tables=None,
    bold_rows=None,
):
    """Builds a ListRowsResponse for a virtual table from rows, a dict of pk
    to a mapping of field to attrs.

    By default columns are sorted by name. Callers that want a specific
    column order give field_order: those fields come first, in that order,
    followed by any others sorted by name. Callers may also give
    default_order_by, the field to sort rows by when the request doesn't
    specify one (otherwise rows are sorted by _pk). Callers may give
    foreign_tables, a map from field to the table its values are pks of, to
    make those columns foreign columns of that table. Callers may give
    bold_rows, the pks (first _pk value) of rows to display in bold."""
    values = values if values else {}
    foreign_tables = foreign_tables if foreign_tables else {}
    type_of = {k: jql_pb2.EntryType.ENUM for k in values}
    type_of.update({k: jql_pb2.EntryType.FOREIGN for k in foreign_tables})
    if default_order_by and not request.order_by:
        defaulted = jql_pb2.ListRowsRequest()
        defaulted.CopyFrom(request)
        defaulted.order_by = default_order_by
        request = defaulted
    filtered = apply_request_parameters(rows.values(), request)
    grouped, groupings = apply_grouping(filtered, request)
    max_lens = gather_max_lens(grouped, [])
    final = apply_request_limits(grouped, request)
    if hide_grouping_fields:
        for row in final:
            for grouping in groupings:
                if grouping.field in row:
                    del row[grouping.field]
    present = set().union(*(final)) - {"-> Item"}
    ordered = [f for f in (field_order or []) if f in present]
    fields = ordered + sorted(present - set(ordered)) or ["None"]
    return jql_pb2.ListRowsResponse(
        table=table_name,
        columns=_fields_to_columns(fields,
                                   type_of,
                                   values,
                                   max_lens,
                                   client=client,
                                   foreign_tables=foreign_tables),
        rows=[
            _mapping_to_row(relative, fields, display_overrides,
                            bold=bool(bold_rows) and
                            (relative.get("_pk") or [None])[0] in bold_rows)
            for relative in final
        ],
        all=len(rows),
        total=len(grouped),
        groupings=groupings,
    )


def reject_new_rows(table_name, request):
    """Raises an error for a write that isn't an update of an existing row.
    Tables whose pks encode the assertions of the row they list use this
    since a write to any other pk (e.g. jql duplicating a row, which writes
    the row's values to its pk plus a suffix) would decode to the
    assertions of the original row and rewrite them."""
    if not request.update_only:
        raise NotImplementedError(
            f"{table_name} does not support creating or duplicating rows")


def return_row(table_name, row):
    fields = sorted(set(row.keys()) - {"-> Item"}) or ["None"]
    return jql_pb2.GetRowResponse(
        table=table_name,
        columns=_fields_to_columns(fields),
        row=jql_pb2.Row(entries=[
            jql_pb2.Entry(
                formatted=format_attrs(row.get(field, [])),
                display_value=present_attrs(row.get(field, [])),
                link=link_attrs(row.get(field, [])),
            ) for field in fields
        ]),
    )


def get_row(list_resp, pk):
    primary = get_primary(list_resp)
    for row in list_resp.rows:
        if row.entries[primary].formatted == pk:
            return jql_pb2.GetRowResponse(
                table='vt.practices',
                columns=list_resp.columns,
                row=row,
            )
    raise ValueError("no such pk", pk)


def possible_targets(client, request, table, candidates=None):
    """Returns a listing of items for the user to select from by filtering
    on the "-> Item" column. By default all nouns and tasks are listed, but
    callers may instead provide the full pks of the candidates to list."""
    if candidates is None:
        candidates = []
        for tgt_table in [schema.Tables.Nouns, schema.Tables.Tasks]:
            response = client.ListRows(jql_pb2.ListRowsRequest(table=tgt_table))
            primary = get_primary(response)
            candidates.extend(f"{tgt_table} {row.entries[primary].formatted}"
                              for row in response.rows)
    entries = [{"_pk": [pk], "-> Item": [pk]} for pk in candidates]
    filtered = apply_request_parameters(entries, request)
    final = apply_request_limits(filtered, request)
    return jql_pb2.ListRowsResponse(
        table=table,
        columns=[jql_pb2.Column(name="-> Item", max_length=30, primary=True)],
        rows=[
            jql_pb2.Row(entries=[jql_pb2.Entry(formatted=entry["-> Item"][0])])
            for entry in final
        ],
        total=len(filtered),
        all=len(entries),
    )


class TimingInfo(object):

    def __init__(self, days_since, days_until, cadence, cadence_pk,
                 active_actions):
        self.days_since = days_since
        self.days_until = days_until
        self.cadence = cadence
        self.cadence_pk = cadence_pk
        self.active_actions = active_actions


def _statuses_for_nouns(client, noun_pks):
    noun_pks = list(noun_pks)
    if not noun_pks:
        return {}
    response = client.ListRows(jql_pb2.ListRowsRequest(
        table=schema.Tables.Nouns,
        conditions=[jql_pb2.Condition(requires=[
            jql_pb2.Filter(
                column=schema.Fields.Identifier,
                in_match=jql_pb2.InMatch(values=noun_pks),
            ),
        ])],
    ))
    primary, cmap = list_rows_meta(response)
    return {
        row.entries[primary].formatted:
            row.entries[cmap[schema.Fields.Status]].formatted
        for row in response.rows
    }


def get_timing_info(client, noun_pks):
    info = {}
    fields, assn_pks = get_fields_for_items_by_pk(client, schema.Tables.Nouns,
                                            noun_pks,
                                            ["Cadence", "StartDate", "Cost"])
    statuses = _statuses_for_nouns(client, noun_pks)
    all_days_since = _days_since(client, noun_pks)
    for noun_pk in noun_pks:
        cadence = fields[noun_pk].get("Cadence", [""])[0]
        start_date = fields[noun_pk].get("StartDate", [""])[0]
        cost = fields[noun_pk].get("Cost", [""])[0]
        is_new_task = statuses.get(noun_pk) in schema.new_task_statuses()
        # Only still-new (exploring/planning/implementing) tasks go based off
        # of their start date; habitual and terminated tasks (satisfied,
        # failed, etc.) are timed purely by their habitual cadence.
        if is_new_task and start_date and cost:
            parsed_start = datetime.strptime(start_date, '%Y-%m-%d')
            expected_days = 2 * (3**(int(cost.split(" ")[0]) - 1))
            expected_end = parsed_start + timedelta(days=expected_days)
            days_until_int = (expected_end - datetime.now()).days
            if days_until_int > 0:
                days_until = "+" + str(days_until_int).zfill(4)
            else:
                days_until = str(days_until_int).zfill(5)
            info[noun_pk] = TimingInfo(
                str((datetime.now() - parsed_start).days).zfill(4), days_until,
                "", "", set())
        # If a cadence is set for the noun then it is habitual and we just calculate
        # based on the cadence and the last time the task was done
        else:
            if noun_pk in all_days_since:
                days_since_int, active_actions = all_days_since[noun_pk]
                days_since = str(days_since_int).zfill(4)
            else:
                days_since, active_actions = "", set()
            days_until = ""
            if cadence and days_since:
                cadence_period = int(cadence.split(" ")[0])
                days_until_int = cadence_period - int(days_since)
                if days_until_int > 0:
                    days_until = "+" + str(days_until_int).zfill(4)
                else:
                    days_until = str(days_until_int).zfill(5)
            info[noun_pk] = TimingInfo(
                days_since,
                days_until,
                cadence,
                assn_pks.get(noun_pk, ""),
                active_actions,
            )
    return info


def _days_since(client, noun_pks):
    noun_to_tasks = collections.defaultdict(list)
    ret = {}
    # TODO once we support multiple conditions this can be done
    # in one query. Other nicities that would make this UX nicer
    #
    # 1. Group by direct/indirect and limit 1 so we get the exact
    #    entry we want
    # 2. Provide a format string for the date entry so we can
    #    convert to UNIX timestamp on the server side
    # 3. Filter columns to just the relevant ones

    # Get matching tasks based on direct/indirect
    for column in [schema.Fields.Direct, schema.Fields.Indirect]:
        tasks_request = jql_pb2.ListRowsRequest(
            table=schema.Tables.Tasks,
            conditions=[
                jql_pb2.Condition(requires=[
                    jql_pb2.Filter(
                        column=column,
                        in_match=jql_pb2.InMatch(values=noun_pks),
                    ),
                ]),
            ],
        )
        tasks_response = client.ListRows(tasks_request)
        _, tasks_cmap = list_rows_meta(tasks_response)
        for row in tasks_response.rows:
            noun_to_tasks[row.entries[tasks_cmap[column]].formatted].append(
                row)

    # Get matching tasks based on properties
    references = [f"@{{nouns {noun_pk}}}" for noun_pk in noun_pks]
    assn_request = jql_pb2.ListRowsRequest(
        table=schema.Tables.Assertions,
        conditions=[
            jql_pb2.Condition(requires=[
                jql_pb2.Filter(
                    column=schema.Fields.Arg1,
                    in_match=jql_pb2.InMatch(values=references),
                ),
            ]),
        ],
    )
    assn_response = client.ListRows(assn_request)
    _, assn_cmap = list_rows_meta(assn_response)
    task_pk_to_nouns = collections.defaultdict(set)
    for row in assn_response.rows:
        noun = strip_foreign_noun(
            row.entries[assn_cmap[schema.Fields.Arg1]].formatted)
        table, pk = row.entries[assn_cmap[schema.Fields.Arg0]].formatted.split(
            " ", 1)
        if table != schema.Tables.Tasks:
            continue
        task_pk_to_nouns[pk].add(noun)

    tasks_request = jql_pb2.ListRowsRequest(
        table=schema.Tables.Tasks,
        conditions=[
            jql_pb2.Condition(requires=[
                jql_pb2.Filter(
                    column=schema.Fields.UDescription,
                    in_match=jql_pb2.InMatch(values=list(task_pk_to_nouns)),
                ),
            ]),
        ],
    )
    tasks_response = client.ListRows(tasks_request)
    tasks_primary, tasks_cmap = list_rows_meta(tasks_response)
    for task in tasks_response.rows:
        pk = task.entries[tasks_primary].formatted
        for noun in task_pk_to_nouns[pk]:
            noun_to_tasks[noun].append(task)
    # Finally iterate over all matching tasks for nouns and construct out response
    for noun, tasks in noun_to_tasks.items():
        for task in tasks:
            start_formatted = task.entries[tasks_cmap[
                schema.Fields.ParamStart]].formatted
            days_since = (datetime.now() -
                          datetime.strptime(start_formatted, "%d %b %Y")).days
            action = task.entries[tasks_cmap[schema.Fields.Action]].formatted
            indirect = task.entries[tasks_cmap[
                schema.Fields.Indirect]].formatted
            status = task.entries[tasks_cmap[schema.Fields.Status]].formatted

            active_actions = ret[noun][1] if noun in ret else set()
            if status in schema.active_statuses():
                active_actions.add((action, indirect))
            if (noun not in ret) or (ret[noun][0] > days_since):
                final_days_since = days_since
            else:
                final_days_since = ret[noun][0]
            ret[noun] = final_days_since, active_actions
    return ret


def insert_attribute(client, full_pk, field, value, order):
    fields = {
        schema.Fields.Relation: f".{field}",
        schema.Fields.Arg0: full_pk,
        schema.Fields.Arg1: value,
        schema.Fields.Order: str(order),
    }
    client.WriteRow(
        jql_pb2.WriteRowRequest(
            table=schema.Tables.Assertions,
            pk=pk_for_assertion(fields),
            fields=fields,
            insert_only=True,
        ))


def overwrite_attribute(client, full_pk, field, value, existing):
    """Sets the value of the item's attribute to the given value, overwriting
    the existing assertion in place if there is one (and removing any others
    for the attribute so that it's left with just the given value). An empty
    value removes the attribute altogether."""
    to_delete = [assn_pk for assn_pk, _ in existing]
    if value:
        if existing:
            assn_pk, _ = existing[0]
            to_delete = to_delete[1:]
            client.WriteRow(
                jql_pb2.WriteRowRequest(
                    table=schema.Tables.Assertions,
                    pk=assn_pk,
                    fields={schema.Fields.Arg1: value},
                    update_only=True,
                ))
        else:
            insert_attribute(client, full_pk, field, value, 0)
    for assn_pk in to_delete:
        client.DeleteRow(
            jql_pb2.DeleteRowRequest(
                table=schema.Tables.Assertions,
                pk=assn_pk,
            ))


def from_bulleted_list(value):
    """The values of a bulleted list ("* a\n* b"), none for an empty value"""
    return value[2:].split("\n* ") if value else []


def order_of(assn_pk):
    """Returns the order of an assertion from its pk, or None if the pk
    isn't in the format that includes it"""
    try:
        _relation, _arg0, order = ast.literal_eval(assn_pk)
        return int(order)
    except (ValueError, SyntaxError, TypeError):
        return None


def replace_attribute(client, full_pk, field, values, existing):
    """Replaces all of the item's assertions for the attribute (existing, a
    list of (assertion pk, value)) with ones for the given values, in order"""
    for assn_pk, _ in existing:
        client.DeleteRow(
            jql_pb2.DeleteRowRequest(
                table=schema.Tables.Assertions,
                pk=assn_pk,
            ))
    for order, value in enumerate(values):
        insert_attribute(client, full_pk, field, value, order)


def toggle_attribute(client, full_pk, field, value, existing):
    """Writes a multi-valued attribute of the item (existing being a list of
    its (assertion pk, value)). A bulleted list (even of one) sets the values
    to exactly those listed, an empty value removes them all, and any other
    value toggles that single value, which is what the jql client sends when
    a value is selected from an enum."""
    if not value or value.startswith("* "):
        replace_attribute(client, full_pk, field, from_bulleted_list(value),
                          existing)
        return
    matching = [assn_pk for assn_pk, current in existing if current == value]
    for assn_pk in matching:
        client.DeleteRow(
            jql_pb2.DeleteRowRequest(
                table=schema.Tables.Assertions,
                pk=assn_pk,
            ))
    if matching:
        return
    orders = [order_of(assn_pk) for assn_pk, _ in existing]
    if None in orders:
        # We can't tell which orders are taken, so renumber them all
        replace_attribute(client, full_pk, field,
                          [current for _, current in existing] + [value],
                          existing)
        return
    insert_attribute(client, full_pk, field, value,
                     max(orders, default=-1) + 1)
