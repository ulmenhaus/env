"""Switching from the active goal cycle to a new one.

A goal cycle is a habitual "Accomplish set goals" task. Its children are

* the cycle's tracking tasks ("Track my habits", "Track my life events &
  practices", "Track my projects & workstreams", and "Track set goals") under
  which its habits, life events, projects & workstreams, and goals live
* the root of its attention cycles ("Attend to agents"): a hierarchy of
  "Attend" tasks for the areas of life the cycle attends to

Starting a new cycle

1. creates the new cycle's root for the quarter starting closest to today
   (so a cycle may be started a few weeks before or after its start date)
2. creates a copy of each of the old cycle's tracking tasks
3. creates a copy of each of the old cycle's attention cycles, preserving
   their hierarchy
4. creates a habit for each active habit template (see
   habits.add_templated_habits)
5. moves every unfinished task over to the new cycle (see below)
6. moves the open checks (checks with a Ready reminder) of the old cycle's
   containers (see below) to their new counterparts and points the
   reminders at the new counterparts
7. marks the old cycle's containers as satisfied

The old cycle's containers are its root, tracking tasks, attention cycles,
and templated habits (habits with a .Template referencing a noun). Every
container except a templated habit whose template is no longer active has a
counterpart in the new cycle. An unfinished task whose parent is a container
with a counterpart is moved under the counterpart, e.g. a pending task in
an attention cycle or a planned occurrence of a templated habit. An
unfinished task whose parent is finished is moved under the counterpart of
its closest container ancestor (unless it has an unfinished ancestor below
that container, which takes it along when it moves). Every other unfinished
task is a descendant of a moved task and so comes along with it.

Moved tasks keep their pks (and so their start dates) so that references to
them (e.g. from the log) stay valid, unless their pk depends on their parent.
"""

import collections
import datetime

from jql import jql_pb2, macro
from timedb import client_utils, habits, pks, schema

ACTION_ACCOMPLISH = "Accomplish"
ACTION_ATTEND = "Attend"
ACTION_TRACK = "Track"
DIRECT_SET_GOALS = "set goals"
DIRECT_MY_HABITS = "my habits"
SPAN_QUARTER = "Quarter"

FINISHED_STATUSES = ("Satisfied", "Failed", "Abandoned")
REMINDER_STATUS_READY = "Ready"

_TASK_DATE_FORMAT = "%d %b %Y"
_QUARTER_START_MONTHS = (1, 4, 7, 10)


def is_finished(task):
    return task[schema.Fields.Status] in FINISHED_STATUSES


def closest_quarter_start(today):
    """The first day of the quarter (Jan, Apr, Jul, or Oct) closest to today"""
    candidates = [
        datetime.date(year, month, 1)
        for year in (today.year - 1, today.year, today.year + 1)
        for month in _QUARTER_START_MONTHS
    ]
    return min(candidates, key=lambda start: abs((start - today).days))


def _format_date(date):
    return date.strftime(_TASK_DATE_FORMAT)


def _list_tasks(client, *filters):
    resp = client.ListRows(jql_pb2.ListRowsRequest(
        table=schema.Tables.Tasks,
        conditions=[jql_pb2.Condition(requires=list(filters))],
    ))
    return _rows_to_dicts(resp)


def _list_assertions(client, *filters):
    resp = client.ListRows(jql_pb2.ListRowsRequest(
        table=schema.Tables.Assertions,
        conditions=[jql_pb2.Condition(requires=list(filters))],
    ))
    return _rows_to_dicts(resp)


def _rows_to_dicts(resp):
    """Rows of a response keyed by pk with their formatted values (unlike
    macro.protos_to_dict which converts dates to ints)"""
    primary, _ = client_utils.list_rows_meta(resp)
    return {
        row.entries[primary].formatted: {
            col.name: row.entries[i].formatted
            for i, col in enumerate(resp.columns)
        }
        for row in resp.rows
    }


def _equal(column, value):
    return jql_pb2.Filter(column=column,
                          equal_match=jql_pb2.EqualMatch(value=value))


def _in(column, values):
    return jql_pb2.Filter(column=column,
                          in_match=jql_pb2.InMatch(values=list(values)))


def query_active_goal_cycle(client):
    """The pk and fields of the active goal cycle's root"""
    roots = _list_tasks(
        client,
        _equal(schema.Fields.Action, ACTION_ACCOMPLISH),
        _equal(schema.Fields.Direct, DIRECT_SET_GOALS),
        _equal(schema.Fields.Status, schema.Values.StatusHabitual),
    )
    if len(roots) != 1:
        raise ValueError(
            f"Expected exactly 1 habitual goal cycle but found {len(roots)}")
    (pk, root), = roots.items()
    return pk, root


class GoalCycleSwitcher(object):
    """Switches from the active goal cycle to a new one starting on the
    quarter closest to today. See the module docstring for details."""

    def __init__(self, client, today=None):
        self.client = client
        self.today = today or datetime.date.today()
        resp = client.ListRows(
            jql_pb2.ListRowsRequest(table=schema.Tables.Actions))
        self.actions = macro.protos_to_dict(resp.columns, resp.rows)
        self.setter = pks.PKSetter(client)
        self.summary = collections.Counter()

    def switch(self):
        old_root_pk, old_root = query_active_goal_cycle(self.client)
        new_start = _format_date(closest_quarter_start(self.today))
        if old_root[schema.Fields.ParamStart] == new_start:
            raise ValueError(
                f"The active goal cycle already starts on {new_start}")
        # Writes are upserts so guard against clobbering a cycle that exists
        existing = _list_tasks(
            self.client,
            _equal(schema.Fields.Action, ACTION_ACCOMPLISH),
            _equal(schema.Fields.Direct, DIRECT_SET_GOALS),
            _equal(schema.Fields.ParamStart, new_start),
        )
        if existing:
            raise ValueError(
                f"A goal cycle starting on {new_start} already exists: {list(existing)}")

        resp = self.client.ListRows(jql_pb2.ListRowsRequest(
            table=schema.Tables.Tasks,
            conditions=[jql_pb2.Condition(requires=[
                jql_pb2.Filter(
                    column=schema.Fields.PrimaryGoal,
                    path_to_match=jql_pb2.PathToMatch(value=old_root_pk)),
            ])],
        ))
        self.tasks = _rows_to_dicts(resp)
        self.tasks[old_root_pk] = old_root
        self.children = collections.defaultdict(list)
        for pk, task in self.tasks.items():
            if pk != old_root_pk:
                self.children[task[schema.Fields.PrimaryGoal]].append(pk)

        # Maps each of the old cycle's containers to its counterpart in the new one
        counterparts = {}
        new_root_pk = self._copy_task(old_root_pk, old_root[schema.Fields.PrimaryGoal],
                                      new_start)
        counterparts[old_root_pk] = new_root_pk
        self.summary["new goal cycle"] += 1

        old_tracks = [
            pk for pk in self.children[old_root_pk]
            if self.tasks[pk][schema.Fields.Action] == ACTION_TRACK
            and not is_finished(self.tasks[pk])
        ]
        for old_track in old_tracks:
            counterparts[old_track] = self._copy_task(old_track, new_root_pk,
                                                      new_start)
            self.summary["new tracking tasks"] += 1

        old_attention_cycles = []
        to_copy = [(pk, new_root_pk) for pk in self.children[old_root_pk]
                   if self.tasks[pk][schema.Fields.Action] == ACTION_ATTEND]
        while to_copy:
            old_cycle, new_parent = to_copy.pop(0)
            new_cycle = self._copy_task(old_cycle, new_parent, new_start)
            counterparts[old_cycle] = new_cycle
            old_attention_cycles.append(old_cycle)
            self.summary["new attention cycles"] += 1
            to_copy.extend(
                (pk, new_cycle) for pk in self.children[old_cycle]
                if self.tasks[pk][schema.Fields.Action] == ACTION_ATTEND)

        old_track_habits, = [
            pk for pk in old_tracks
            if self.tasks[pk][schema.Fields.Direct] == DIRECT_MY_HABITS
        ] or [None]
        old_templated_habits = self._templated_habits(old_track_habits)
        if old_track_habits is not None:
            new_track_habits = counterparts[old_track_habits]
            template_to_new_habit = habits.add_templated_habits(
                self.client,
                self.tasks[old_track_habits][schema.Fields.Direct],
                new_track_habits,
                SPAN_QUARTER,
                new_start,
                actions=self.actions,
            )
            self.summary["new templated habits"] += len(template_to_new_habit)
            counterparts.update(
                self._match_templated_habits(old_templated_habits,
                                             template_to_new_habit))

        containers = (set(counterparts) | set(old_templated_habits))
        self._move_unfinished_tasks(containers, counterparts)
        self._repoint_habit_references(counterparts, old_templated_habits)
        self._move_open_checks(counterparts)

        for pk in [*old_templated_habits, *old_attention_cycles, *old_tracks,
                   old_root_pk]:
            self._mark_satisfied(pk)
        return new_root_pk

    def _copy_task(self, old_pk, new_parent, new_start):
        new_task = dict(self.tasks[old_pk])
        del new_task[schema.Fields.UDescription]
        new_task[schema.Fields.PrimaryGoal] = new_parent
        new_task[schema.Fields.ParamStart] = new_start
        new_task['Param~Span'] = SPAN_QUARTER
        new_task[schema.Fields.Status] = schema.Values.StatusHabitual
        new_pk = pks.pk_for_task(new_task, self.actions)
        self.client.WriteRow(jql_pb2.WriteRowRequest(
            table=schema.Tables.Tasks,
            pk=new_pk,
            fields=new_task,
            insert_only=True,
        ))
        return new_pk

    def _templated_habits(self, track_habits_pk):
        """The old cycle's habits (under its track task) that were created from
        a template mapped to the pk of their template's noun"""
        if track_habits_pk is None:
            return {}
        habit_pks = [
            pk for pk in self.children[track_habits_pk]
            if schema.indirect_indicates_habit(self.tasks[pk][schema.Fields.Indirect])
        ]
        if not habit_pks:
            return {}
        templates = _list_assertions(
            self.client,
            _equal(schema.Fields.Relation, ".Template"),
            _in(schema.Fields.Arg0, [f"{schema.Tables.Tasks} {pk}" for pk in habit_pks]),
        )
        templated = {}
        for assn in templates.values():
            noun = habits.parse_noun_ref(assn[schema.Fields.Arg1])
            if noun:
                templated[client_utils.parse_full_pk(assn[schema.Fields.Arg0])[1]] = noun
        return templated

    def _match_templated_habits(self, old_templated_habits, template_to_new_habit):
        """The new habit for each of the old cycle's templated habits whose
        template is still active. Matched by template and, failing that (e.g.
        for a malformed template reference), by action, direct and indirect if
        that's unambiguous."""
        by_mandate = collections.defaultdict(list)
        for new_pk in template_to_new_habit.values():
            by_mandate[self._mandate_of_new(new_pk)].append(new_pk)
        matches = {}
        for old_pk, noun in old_templated_habits.items():
            if noun in template_to_new_habit:
                matches[old_pk] = template_to_new_habit[noun]
                continue
            task = self.tasks[old_pk]
            candidates = by_mandate[(task[schema.Fields.Action],
                                     task[schema.Fields.Direct],
                                     task[schema.Fields.Indirect])]
            if len(candidates) == 1:
                matches[old_pk] = candidates[0]
        return matches

    def _mandate_of_new(self, new_pk):
        resp = self.client.GetRow(
            jql_pb2.GetRowRequest(table=schema.Tables.Tasks, pk=new_pk))
        task = macro.proto_to_dict(resp.columns, resp.row)
        return (task[schema.Fields.Action], task[schema.Fields.Direct],
                task[schema.Fields.Indirect])

    def _destination(self, pk, containers, counterparts):
        """Where an unfinished non-container task should be moved to: the
        counterpart of its parent or of the closest container ancestor if its
        parent is finished. None if it comes along with its parent or an
        unfinished ancestor."""
        parent = self.tasks[pk][schema.Fields.PrimaryGoal]
        while True:
            if parent in counterparts:
                return counterparts[parent]
            if parent not in containers and not is_finished(self.tasks[parent]):
                return None
            # A finished task or a container without a counterpart (a templated
            # habit whose template is no longer active)
            parent = self.tasks[parent][schema.Fields.PrimaryGoal]

    def _move_unfinished_tasks(self, containers, counterparts):
        moves = {}
        for pk, task in self.tasks.items():
            if pk in containers or is_finished(task):
                continue
            destination = self._destination(pk, containers, counterparts)
            if destination is not None:
                moves[pk] = destination
        for pk, destination in moves.items():
            self.client.WriteRow(jql_pb2.WriteRowRequest(
                table=schema.Tables.Tasks,
                pk=pk,
                fields={schema.Fields.PrimaryGoal: destination},
                update_only=True,
            ))
            # Some actions' pks are derived from the task's parent. Others are
            # left alone (even if stale) so that references to them stay valid
            action = self.actions.get(self.tasks[pk][schema.Fields.Action], {})
            if action.get(schema.Fields.Parent):
                self.setter.update_task(pk)
            self.summary["moved unfinished tasks"] += 1

    def _repoint_habit_references(self, counterparts, old_templated_habits):
        """Points the .Habit of each unfinished occurrence of an old templated
        habit (which may live elsewhere, e.g. with the life events) at the new
        habit"""
        refs = {
            f"@{{{schema.Tables.Tasks} {old}}}": f"@{{{schema.Tables.Tasks} {counterparts[old]}}}"
            for old in old_templated_habits if old in counterparts
        }
        if not refs:
            return
        assns = _list_assertions(
            self.client,
            _equal(schema.Fields.Relation, ".Habit"),
            _in(schema.Fields.Arg1, refs),
        )
        for assn_pk, assn in assns.items():
            table, task_pk = client_utils.parse_full_pk(assn[schema.Fields.Arg0])
            if table != schema.Tables.Tasks:
                continue
            task = self.tasks.get(task_pk)
            if task is None:
                # The task may have been renamed when moved
                try:
                    resp = self.client.GetRow(jql_pb2.GetRowRequest(
                        table=schema.Tables.Tasks, pk=task_pk))
                except Exception:
                    continue
                task = macro.proto_to_dict(resp.columns, resp.row)
            if is_finished(task):
                continue
            self._update_assertion(assn_pk, assn, {
                schema.Fields.Arg1: refs[assn[schema.Fields.Arg1]]})
            self.summary["repointed habit occurrences"] += 1

    def _move_open_checks(self, counterparts):
        """Moves each check of an old container that has a Ready reminder to
        the container's counterpart and points the container's Ready
        reminders at the counterpart"""
        task_refs = {
            f"@{{{schema.Tables.Tasks} {old}}}": new
            for old, new in counterparts.items()
        }
        reminder_tasks = _list_assertions(
            self.client,
            _equal(schema.Fields.Relation, ".Task"),
            _in(schema.Fields.Arg1, task_refs),
        )
        if not reminder_tasks:
            return
        reminder_ids = [assn[schema.Fields.Arg0] for assn in reminder_tasks.values()]
        reminder_attrs = _list_assertions(
            self.client,
            _in(schema.Fields.Relation, [".Status", ".Check"]),
            _in(schema.Fields.Arg0, reminder_ids),
        )
        status = {}
        check = collections.defaultdict(str)
        for assn in reminder_attrs.values():
            if assn[schema.Fields.Relation] == ".Status":
                status[assn[schema.Fields.Arg0]] = assn[schema.Fields.Arg1]
            else:
                check[assn[schema.Fields.Arg0]] = assn[schema.Fields.Arg1]

        open_checks = set()  # (old container pk, check text)
        for assn_pk, assn in reminder_tasks.items():
            reminder = assn[schema.Fields.Arg0]
            if status.get(reminder) != REMINDER_STATUS_READY:
                continue
            old_ref = assn[schema.Fields.Arg1]
            new_pk = task_refs[old_ref]
            self._update_assertion(assn_pk, assn, {
                schema.Fields.Arg1: f"@{{{schema.Tables.Tasks} {new_pk}}}"})
            self.summary["repointed reminders"] += 1
            if check[reminder]:
                open_checks.add((client_utils.parse_foreign(old_ref)[1], check[reminder]))

        if not open_checks:
            return
        old_containers = {old for old, _ in open_checks}
        checks = _list_assertions(
            self.client,
            _equal(schema.Fields.Relation, ".Check"),
            _in(schema.Fields.Arg0, [f"{schema.Tables.Tasks} {pk}" for pk in old_containers]),
        )
        for assn_pk, assn in checks.items():
            old_pk = client_utils.parse_full_pk(assn[schema.Fields.Arg0])[1]
            if (old_pk, assn[schema.Fields.Arg1]) not in open_checks:
                continue
            self._update_assertion(assn_pk, assn, {
                schema.Fields.Arg0: f"{schema.Tables.Tasks} {counterparts[old_pk]}"})
            self.summary["moved open checks"] += 1

    def _update_assertion(self, assn_pk, assn, fields):
        self.client.WriteRow(jql_pb2.WriteRowRequest(
            table=schema.Tables.Assertions,
            pk=assn_pk,
            fields=fields,
            update_only=True,
        ))
        # Structured assertion pks are derived from their Arg0 whereas others
        # (e.g. those created by execute) are random and left alone
        if assn_pk == pks.pk_for_assertion(assn):
            self.setter.update_assertion(assn_pk)

    def _mark_satisfied(self, pk):
        if is_finished(self.tasks[pk]):
            return
        self.client.WriteRow(jql_pb2.WriteRowRequest(
            table=schema.Tables.Tasks,
            pk=pk,
            fields={schema.Fields.Status: schema.Values.StatusSatisfied},
            update_only=True,
        ))
        self.summary["closed out"] += 1


def start_new_goal_cycle(client, today=None):
    """Switches to a new goal cycle (see the module docstring) returning the
    pk of its root and a summary of the changes made"""
    switcher = GoalCycleSwitcher(client, today=today)
    new_root_pk = switcher.switch()
    return new_root_pk, dict(switcher.summary)
