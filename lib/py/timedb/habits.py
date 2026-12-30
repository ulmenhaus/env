"""Queries and calculations for habits: tasks with "regularity" as their
indirect whose children are the habit's individual occurrences."""

import collections
import datetime

from jql import jql_pb2, macro
from timedb import client_utils, schema
from timedb.pks import pk_for_assertion, pk_for_task

REGULARITY = "regularity"
_DATE_FORMAT = "%d %b %Y"


def query_active_cycle_pk(client):
    """The pk of the task for the active goal-setting cycle, which all of
    the cycle's habits descend from"""
    tasks = client.ListRows(
        jql_pb2.ListRowsRequest(
            table=schema.Tables.Tasks,
            conditions=[
                jql_pb2.Condition(requires=[
                    jql_pb2.Filter(
                        column=schema.Fields.Status,
                        equal_match=jql_pb2.EqualMatch(
                            value=schema.Values.StatusHabitual),
                    ),
                    jql_pb2.Filter(
                        column=schema.Fields.Action,
                        equal_match=jql_pb2.EqualMatch(value='Accomplish'),
                    ),
                    jql_pb2.Filter(
                        column=schema.Fields.Direct,
                        equal_match=jql_pb2.EqualMatch(value='set goals'),
                    ),
                ])
            ],
        ))
    primary = client_utils.get_primary(tasks)
    return tasks.rows[0].entries[primary].formatted


def query_descendants(client, ancestor_pk):
    """All tasks descending from the task with ancestor_pk"""
    return client.ListRows(
        jql_pb2.ListRowsRequest(
            table=schema.Tables.Tasks,
            conditions=[
                jql_pb2.Condition(requires=[
                    jql_pb2.Filter(
                        column=schema.Fields.PrimaryGoal,
                        path_to_match=jql_pb2.PathToMatch(value=ancestor_pk),
                    ),
                ])
            ],
        ))


class SuccessRate(object):
    """How many of a habit's finished occurrences were successful"""

    def __init__(self, successes=0, total=0):
        self.successes = successes
        self.total = total

    @property
    def percentage(self):
        """The success rate as a whole percentage (rounded down), 100 for a
        habit without any finished occurrences"""
        return (self.successes * 100) // self.total if self.total else 100

    def __eq__(self, other):
        return isinstance(other, SuccessRate) and (
            self.successes, self.total) == (other.successes, other.total)

    def __repr__(self):
        return f"SuccessRate({self.successes}, {self.total})"


def habit_pks(tasks):
    """The pks of the habits in tasks (a ListRowsResponse of tasks)"""
    primary, cmap = client_utils.list_rows_meta(tasks)
    return [
        task.entries[primary].formatted for task in tasks.rows
        if task.entries[cmap[schema.Fields.Indirect]].formatted == REGULARITY
    ]


def success_rates(tasks, before=None):
    """The SuccessRate of each habit in tasks (a ListRowsResponse of tasks
    including both the habits and their occurrences) by the habit's pk.

    An occurrence is finished once its status is no longer active and
    successful if it's satisfied. If before (a datetime.date) is given, only
    occurrences starting before then are counted."""
    primary, cmap = client_utils.list_rows_meta(tasks)
    children = collections.defaultdict(list)
    for task in tasks.rows:
        children[task.entries[cmap[schema.Fields.PrimaryGoal]].formatted].append(
            task)
    rates = {}
    for habit_pk in habit_pks(tasks):
        rate = SuccessRate()
        for child in children[habit_pk]:
            if before is not None and not _starts_before(
                    child.entries[cmap[schema.Fields.ParamStart]].formatted,
                    before):
                continue
            status = child.entries[cmap[schema.Fields.Status]].formatted
            if status in schema.active_statuses():
                continue
            rate.total += 1
            if status == schema.Values.StatusSatisfied:
                rate.successes += 1
        rates[habit_pk] = rate
    return rates


def _starts_before(start, before):
    # Occurrences without a (parseable) start can't be placed in time so
    # they're always counted
    try:
        return datetime.datetime.strptime(start, _DATE_FORMAT).date() < before
    except ValueError:
        return True


def habit_name(habit_pk):
    """The name of a habit without its mode, parameters, or cycle, e.g. "Do
    my morning meditation" for "Do my morning meditation with regularity,
    freq=1, span=day (Quarter of 01 Jan 2026)\""""
    return habit_pk.split(f" with {REGULARITY}", 1)[0]


def parse_possible_timedb_ref(val):
    """The pk of a noun reference (e.g. "@{nouns X}" -> "X") or val itself if
    it isn't one"""
    return val.split("@{nouns ")[1].split("}")[0] if val.startswith(
        "@{nouns ") else val


def parse_noun_ref(val):
    """The pk of a noun reference or "" if val isn't one"""
    return val.split("@{nouns ")[1].split("}")[0] if val.startswith(
        "@{nouns ") else ''


def query_track_habits_task(client):
    """The (pk, span, start) of the habitual "Track my habits" task that
    templated habits are created under"""
    resp = client.ListRows(jql_pb2.ListRowsRequest(
        table=schema.Tables.Tasks,
        conditions=[jql_pb2.Condition(requires=[
            jql_pb2.Filter(column=schema.Fields.Action, equal_match=jql_pb2.EqualMatch(value='Track')),
            jql_pb2.Filter(column=schema.Fields.Direct, equal_match=jql_pb2.EqualMatch(value='my habits')),
            jql_pb2.Filter(column=schema.Fields.Status, equal_match=jql_pb2.EqualMatch(value=schema.Values.StatusHabitual)),
        ])],
    ))
    if not resp.rows:
        raise ValueError("Track my habits task not found")
    if len(resp.rows) > 1:
        raise ValueError(
            f"Expected exactly 1 habitual Track my habits task but found {len(resp.rows)}")
    primary, cmap = client_utils.list_rows_meta(resp)
    row = resp.rows[0]
    return (
        row.entries[primary].formatted,
        row.entries[cmap['Param~Span']].formatted,
        row.entries[cmap[schema.Fields.ParamStart]].formatted,
    )


def _write_assertion(client, relation, arg0, arg1, order=0):
    assn = {
        schema.Fields.Relation: relation,
        schema.Fields.Arg0: arg0,
        schema.Fields.Arg1: arg1,
        schema.Fields.Order: str(order),
    }
    client.WriteRow(jql_pb2.WriteRowRequest(
        table=schema.Tables.Assertions,
        pk=pk_for_assertion(assn),
        fields=assn,
        insert_only=True,
    ))


def add_templated_habits(client, template_parent_pk, track_pk, track_span,
                         track_start, actions=None):
    """Creates a habitual task under the track task (track_pk, whose span and
    start the habits share) for each active habit template: each child noun of
    template_parent_pk whose HabitStatus is Active, with the habit's action,
    direct, and parameters given by its HabitAction, HabitDirect, and
    HabitParameters attributes.

    Each new habit gets a .Template referencing its template noun and copies
    of the template's .Domain (from HabitDomain), .DayPlanOrder,
    .DayPlanGroup, and .DayPlanMisc. A template's .GroupUnder (referencing another template) is
    translated into a .GroupUnder referencing that template's new habit when
    both are created here.

    Returns the pk of the new habit for each template noun's pk."""
    children_resp = client.ListRows(jql_pb2.ListRowsRequest(
        table=schema.Tables.Nouns,
        conditions=[jql_pb2.Condition(requires=[
            jql_pb2.Filter(column=schema.Fields.Parent, equal_match=jql_pb2.EqualMatch(value=template_parent_pk)),
        ])],
    ))
    children_primary, _ = client_utils.list_rows_meta(children_resp)
    child_pks = [row.entries[children_primary].formatted for row in children_resp.rows]
    if not child_pks:
        return {}

    fields, _ = client_utils.get_fields_for_items_by_pk(client, schema.Tables.Nouns, child_pks)

    if actions is None:
        resp = client.ListRows(jql_pb2.ListRowsRequest(table=schema.Tables.Actions))
        actions = macro.protos_to_dict(resp.columns, resp.rows)

    noun_pk_to_task_pk = {}
    group_under_refs = {}

    for child_pk, child_fields in fields.items():
        if (child_fields.get('HabitStatus') or [''])[0] != 'Active':
            continue
        action = (child_fields.get('HabitAction') or [''])[0]
        direct = parse_possible_timedb_ref((child_fields.get('HabitDirect') or [''])[0])
        parameters = (child_fields.get('HabitParameters') or [''])[0]
        habit_domain = (child_fields.get('HabitDomain') or [''])[0]
        if not action:
            continue
        new_task = {
            schema.Fields.Action: action,
            schema.Fields.Direct: direct,
            schema.Fields.Indirect: REGULARITY,
            schema.Fields.Parameters: parameters,
            'Param~Span': track_span,
            schema.Fields.ParamStart: track_start,
            schema.Fields.PrimaryGoal: track_pk,
            schema.Fields.Status: schema.Values.StatusHabitual,
        }
        new_pk = pk_for_task(new_task, actions)
        client.WriteRow(jql_pb2.WriteRowRequest(
            table=schema.Tables.Tasks,
            pk=new_pk,
            fields=new_task,
            insert_only=True,
        ))
        noun_pk_to_task_pk[child_pk] = new_pk
        group_under_noun_pk = parse_noun_ref((child_fields.get('GroupUnder') or [''])[0])
        if group_under_noun_pk:
            group_under_refs[child_pk] = group_under_noun_pk
        _write_assertion(client, '.Template', f"tasks {new_pk}", f"@{{nouns {child_pk}}}")
        if habit_domain:
            _write_assertion(client, '.Domain', f"tasks {new_pk}", habit_domain)
        for attr in ('DayPlanOrder', 'DayPlanGroup', 'DayPlanMisc'):
            for i, val in enumerate(child_fields.get(attr) or []):
                if val:
                    _write_assertion(client, f'.{attr}', f"tasks {new_pk}", val, order=i)

    # Second pass: translate each child's noun-level .GroupUnder (pointing at another
    # habit template noun) into a task-level .GroupUnder pointing at that noun's newly
    # created habit task. Only resolvable when the parent noun was also processed in this
    # run -- if it wasn't Active, or isn't a sibling under the same parent noun, the
    # grouping is skipped rather than issuing an extra lookup.
    for child_pk, parent_noun_pk in group_under_refs.items():
        parent_task_pk = noun_pk_to_task_pk.get(parent_noun_pk)
        if not parent_task_pk:
            continue
        child_task_pk = noun_pk_to_task_pk[child_pk]
        _write_assertion(client, '.GroupUnder', f"tasks {child_task_pk}", f"@{{tasks {parent_task_pk}}}")
    return noun_pk_to_task_pk
