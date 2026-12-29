"""Progress of a goal cycle's workstreams, projects and goals.

Something is a project if it's either

* a noun whose Relation is Project
* a noun or task with a .Class of @{nouns Project}

A project's .ProjectPlan assertions reference its project plans (nouns),
each progressing with each finished child noun of the plan's workstreams
(the nouns under the plan whose Feed is manual).

A project's .Workstream assertions reference its workstreams (tasks), each
of which is one of

* a breakdown (a task with "breakdown" as its indirect): progressing with
  each distinct direct of its finished child tasks, out of the nouns under
  the breakdown's direct
* an incremental (a task with "incrementality" as its indirect):
  progressing with the furthest value of its child tasks along its
  parameters' range
* an ad-hoc regularity (a task with "regularity" as its indirect and
  adhoc=True in its parameters): progressing with each of its finished
  occurrences, out of the larger of its number of occurrences and the
  estimate in its parameters (if any) or out of just its number of
  occurrences once it's finished. Its occurrences are its child tasks and
  any tasks (wherever they're stored) with a .Habit referencing it. Regularities without adhoc=True are habits rather than
  workstreams so they're excluded.
* an ad-hoc task (any other task): done once it's finished

A project's .Goal assertions reference the goals it contributes to (tasks
with a goal action, see schema.ProjectManagementValues.is_goal_action). A
project's progress is the sum of its project plans' and workstreams' and a
goal's progress is the sum of the unique project plans and workstreams of
all the projects that have it as a goal. (Below, "workstreams" includes
project plans where it's about progress, e.g. in Progress.calculate.)

A .Workstream referencing a noun or a .ProjectPlan referencing a task is
ignored.

Progress can be calculated as of a date, counting only the work done before
then: tasks starting before the date and nouns finished before it. A noun
has no date of its own so it's finished as of the latest start of the
finished tasks whose direct it is (and undated, so always counted, if there
are none).
"""

import ast
import collections
import datetime
import re

from jql import jql_pb2
from timedb import client_utils, schema

_DATE_FORMAT = "%d %b %Y"


class ProgressAmount(object):

    def __init__(self, progress=0, total=0):
        self.progress = progress
        self.total = total

    def __repr__(self):
        return str(dict(progres=self.progress, total=self.total))

    def __eq__(self, other):
        return isinstance(other, ProgressAmount) and (
            self.progress, self.total) == (other.progress, other.total)

    def percentage(self):
        if self.total == 0:
            return 0
        return int(self.progress * 100 / self.total)

    def bar(self):
        blocks = self.percentage() // 4
        bar = "█" * blocks
        bar += " " * (25 - blocks)
        bar += "|"
        return bar


def goal_pks(tasks):
    """The pks of the goals in tasks (a ListRowsResponse of tasks)"""
    primary, cmap = client_utils.list_rows_meta(tasks)
    return [
        task.entries[primary].formatted for task in tasks.rows
        if schema.ProjectManagementValues.is_goal_action(
            task.entries[cmap[schema.Fields.Action]].formatted)
    ]


def goal_name(goal_pk):
    """The name of a goal without its cycle, e.g. "Improve my physical
    fitness with my weight at 150 lbs" for "Improve my physical fitness with
    my weight at 150 lbs (Quarter of 01 Jan 2026)\""""
    name, separator, _ = goal_pk.rpartition(" (")
    return name if separator else goal_pk


PROJECT_RELATION = "Project"
WORKSTREAM_RELATION = ".Workstream"
PROJECT_PLAN_RELATION = ".ProjectPlan"
GOAL_RELATION = ".Goal"
# The table of the entries each relation from a project to the things that
# progress it references
_WORKSTREAM_TABLES = {
    WORKSTREAM_RELATION: schema.Tables.Tasks,
    PROJECT_PLAN_RELATION: schema.Tables.Nouns,
}
PROJECT_CLASS = "@{nouns Project}"
BREAKDOWN = "breakdown"
INCREMENTALITY = "incrementality"
REGULARITY = "regularity"


class Progress(object):
    """Calculates the progress of the workstreams, projects and goals of a
    cycle, given tasks (a ListRowsResponse of the cycle's tasks). Queries
    are made once and reused across calculations."""

    def __init__(self, client, tasks):
        self.client = client
        self.goal_pks = goal_pks(tasks)
        primary, cmap = client_utils.list_rows_meta(tasks)
        self.cycle_tasks = {
            row.entries[primary].formatted for row in tasks.rows
        }
        # Tasks (by pk) as {column: value} and their children's pks
        self.tasks = {}
        self.children = collections.defaultdict(list)
        self._index_tasks(tasks)
        self._loaded = False

    def calculate(self, before=None):
        """Returns ({workstream: ProgressAmount}, {project: ProgressAmount},
        {goal pk: ProgressAmount}) counting only work done before before (a
        datetime.date) if given. Workstreams and projects are full pks, e.g.
        "tasks <pk>" or "nouns <pk>", and only those of the cycle's projects
        (see projects) are included."""
        self._load()
        workstreams = {
            workstream: self._workstream_progress(workstream, before)
            for project in self.projects()
            for workstream in self.project_workstreams[project]
            if self._is_workstream(workstream)
        }
        projects = {
            project: _total(workstreams[workstream]
                            for workstream in self.project_workstreams[project]
                            if workstream in workstreams)
            for project in self.projects()
        }
        goal2workstreams = {goal: [] for goal in self.goal_pks}
        for project, goals in self.project_goals.items():
            for goal in goals:
                if goal in goal2workstreams:
                    goal2workstreams[goal].extend(
                        self.project_workstreams[project])
        goals = {}
        for goal, goal_workstreams in goal2workstreams.items():
            goals[goal] = _total(
                self._workstream_progress(workstream, before)
                if workstream not in workstreams else workstreams[workstream]
                for workstream in dict.fromkeys(goal_workstreams)
                if self._is_workstream(workstream))
        return workstreams, projects, goals

    def _is_workstream(self, workstream):
        """Whether workstream (a full pk) counts towards progress: anything
        but a regularity without adhoc=True"""
        table, pk = client_utils.parse_full_pk(workstream)
        task = self.tasks.get(pk) if table == schema.Tables.Tasks else None
        if task is None or task[schema.Fields.Indirect] != REGULARITY:
            return True
        return parse_parameters(task[schema.Fields.Parameters]).get(
            "adhoc") is True

    def projects(self):
        """The full pks of the cycle's projects: those with a goal in the
        cycle, those of its tasks that are projects, and ongoing nouns that
        are projects"""
        self._load()
        return [
            project for project in self.project_workstreams
            if set(self.project_goals[project]) & set(self.goal_pks) or
            project in self._cycle_projects
        ]

    def describe(self, workstream):
        """A short description of a workstream (a full pk)"""
        table, pk = client_utils.parse_full_pk(workstream)
        task = self.tasks.get(pk) if table == schema.Tables.Tasks else None
        if task is None:
            return pk
        # TODO technically I need to include any prepositions from the action
        # so should use the pk library, but this is good enough for most purposes
        return f"{task[schema.Fields.Action]} {task[schema.Fields.Direct]}"

    def _index_tasks(self, resp):
        primary, cmap = client_utils.list_rows_meta(resp)
        for row in resp.rows:
            task = {
                column: row.entries[i].formatted
                for column, i in cmap.items()
            }
            pk = row.entries[primary].formatted
            if pk in self.tasks:
                continue
            self.tasks[pk] = task
            self.children[task[schema.Fields.PrimaryGoal]].append(pk)

    def _load(self):
        if self._loaded:
            return
        self._loaded = True
        noun_projects = self._list(
            schema.Tables.Nouns,
            [_equal(schema.Fields.NounRelation, PROJECT_RELATION)])
        project_statuses = {
            client_utils.full_pk(schema.Tables.Nouns, pk):
            row[schema.Fields.Status]
            for pk, row in noun_projects.items()
        }
        classed_nouns = []
        for assn in self._list(schema.Tables.Assertions, [
                _equal(schema.Fields.Relation, ".Class"),
                _equal(schema.Fields.Arg1, PROJECT_CLASS),
        ]).values():
            arg0 = assn[schema.Fields.Arg0]
            table, pk = client_utils.parse_full_pk(arg0)
            if table == schema.Tables.Tasks:
                project_statuses.setdefault(arg0, None)
            elif table == schema.Tables.Nouns:
                classed_nouns.append(pk)
        if classed_nouns:
            for pk, row in self._list(schema.Tables.Nouns, [
                    _in(schema.Fields.Identifier, classed_nouns),
            ]).items():
                project_statuses[client_utils.full_pk(
                    schema.Tables.Nouns, pk)] = row[schema.Fields.Status]
        self.project_workstreams = {project: [] for project in project_statuses}
        self.project_goals = {project: [] for project in project_statuses}
        self._cycle_projects = {
            project for project, status in project_statuses.items()
            if (status is None and client_utils.parse_full_pk(project)[1] in
                self.cycle_tasks) or status in schema.active_statuses()
        }
        if project_statuses:
            assns = self._list(schema.Tables.Assertions, [
                _in(schema.Fields.Arg0, list(project_statuses)),
                _in(schema.Fields.Relation,
                    [WORKSTREAM_RELATION, PROJECT_PLAN_RELATION, GOAL_RELATION]),
            ], order_by=schema.Fields.Order)
            for assn in assns.values():
                ref = assn[schema.Fields.Arg1]
                if not ref or not client_utils.is_foreign(ref):
                    continue
                project = assn[schema.Fields.Arg0]
                relation = assn[schema.Fields.Relation]
                if relation in _WORKSTREAM_TABLES:
                    # Project plans and workstreams count towards progress alike
                    table, _ = client_utils.parse_foreign(ref)
                    if table != _WORKSTREAM_TABLES[relation]:
                        continue
                    workstream = client_utils.strip_foreign(ref)
                    if workstream not in self.project_workstreams[project]:
                        self.project_workstreams[project].append(workstream)
                else:
                    table, goal = client_utils.parse_foreign(ref)
                    if table == schema.Tables.Tasks:
                        self.project_goals[project].append(goal)
        workstreams = {
            workstream
            for workstreams in self.project_workstreams.values()
            for workstream in workstreams
        }
        task_workstreams = [
            pk for table, pk in map(client_utils.parse_full_pk, workstreams)
            if table == schema.Tables.Tasks
        ]
        plans = [
            pk for table, pk in map(client_utils.parse_full_pk, workstreams)
            if table == schema.Tables.Nouns
        ]
        # Workstreams (and their children) from outside of the cycle
        missing = [pk for pk in task_workstreams if pk not in self.tasks]
        if missing:
            self._index_tasks(self._query(schema.Tables.Tasks,
                                          [_in("_Description", missing)]))
            self._index_tasks(self._query(
                schema.Tables.Tasks, [_in(schema.Fields.PrimaryGoal, missing)]))
        # Occurrences of regularities stored elsewhere referencing them by .Habit
        self.habit_occurrences = collections.defaultdict(list)
        regularities = [
            pk for pk in task_workstreams if pk in self.tasks and
            self.tasks[pk][schema.Fields.Indirect] == REGULARITY
        ]
        if regularities:
            references = self._list(schema.Tables.Assertions, [
                _equal(schema.Fields.Relation, ".Habit"),
                _in(schema.Fields.Arg1, [
                    client_utils.foreign_pk(schema.Tables.Tasks, pk)
                    for pk in regularities
                ]),
            ])
            occurrences = {}
            for assn in references.values():
                table, occurrence = client_utils.parse_full_pk(
                    assn[schema.Fields.Arg0])
                if table == schema.Tables.Tasks:
                    occurrences[occurrence] = client_utils.parse_foreign(
                        assn[schema.Fields.Arg1])[1]
            missing = [pk for pk in occurrences if pk not in self.tasks]
            if missing:
                self._index_tasks(self._query(schema.Tables.Tasks,
                                              [_in("_Description", missing)]))
            for occurrence, habit in occurrences.items():
                if occurrence in self.tasks:
                    self.habit_occurrences[habit].append(occurrence)
        # Nouns under breakdowns and under plans' workstreams
        self.plan_workstreams = {}
        for plan in plans:
            self.plan_workstreams[plan] = list(
                self._list(schema.Tables.Nouns, [
                    jql_pb2.Filter(
                        column=schema.Fields.Parent,
                        path_to_match=jql_pb2.PathToMatch(value=plan),
                    ),
                    _equal(schema.Fields.Feed, 'manual'),
                ]))
        parents = [
            self.tasks[pk][schema.Fields.Direct] for pk in task_workstreams
            if pk in self.tasks and
            self.tasks[pk][schema.Fields.Indirect] == BREAKDOWN
        ] + [
            workstream for plan_workstreams in self.plan_workstreams.values()
            for workstream in plan_workstreams
        ]
        self.noun_children = collections.defaultdict(list)
        if parents:
            for pk, noun in self._list(
                    schema.Tables.Nouns,
                [_in(schema.Fields.Parent, parents)]).items():
                self.noun_children[noun[schema.Fields.Parent]].append(
                    (pk, noun[schema.Fields.Status]))
        plan_nouns = [
            pk for plan_workstreams in self.plan_workstreams.values()
            for workstream in plan_workstreams
            for pk, _ in self.noun_children[workstream]
        ]
        self.noun_completions = self._noun_completions(plan_nouns)

    def _workstream_progress(self, workstream, before):
        table, pk = client_utils.parse_full_pk(workstream)
        if table == schema.Tables.Nouns:
            return self._plan_progress(pk, before)
        task = self.tasks.get(pk)
        if task is None:
            return ProgressAmount()
        if task[schema.Fields.Indirect] == BREAKDOWN:
            return self._breakdown_progress(pk, task, before)
        if task[schema.Fields.Indirect] == INCREMENTALITY:
            return self._incremental_progress(pk, task, before)
        if task[schema.Fields.Indirect] == REGULARITY:
            return self._regularity_progress(pk, task, before)
        done = _finished(task[schema.Fields.Status]) and _starts_before(
            task[schema.Fields.ParamStart], before)
        return ProgressAmount(int(done), 1)

    def _plan_progress(self, plan, before):
        progress = ProgressAmount()
        for workstream in self.plan_workstreams.get(plan, []):
            for noun, status in self.noun_children[workstream]:
                progress.total += 1
                if _finished(status) and (before is None or
                                          self._finished_before(noun, before)):
                    progress.progress += 1
        return progress

    def _breakdown_progress(self, pk, task, before):
        done = {
            self.tasks[child][schema.Fields.Direct]
            for child in self.children[pk]
            if _finished(self.tasks[child][schema.Fields.Status]) and
            _starts_before(self.tasks[child][schema.Fields.ParamStart], before)
        }
        return ProgressAmount(
            len(done), len(self.noun_children[task[schema.Fields.Direct]]))

    def _regularity_progress(self, pk, task, before):
        children = [
            self.tasks[occurrence] for occurrence in dict.fromkeys(
                self.children[pk] + self.habit_occurrences[pk])
        ]
        done = sum(
            1 for child in children
            if _finished(child[schema.Fields.Status]) and
            _starts_before(child[schema.Fields.ParamStart], before))
        total = len(children)
        if not _finished(task[schema.Fields.Status]):
            estimate = parse_parameters(task[schema.Fields.Parameters]).get(
                "estimate")
            if isinstance(estimate, int):
                total = max(total, estimate)
        return ProgressAmount(done, total)

    def _incremental_progress(self, pk, task, before):
        param_values = eval(f"dict({task[schema.Fields.Parameters]})")
        end_delta = 1 if param_values['start'] < param_values['end'] else -1
        task_values = list(
            range(param_values['start'], param_values['end'] + end_delta,
                  param_values['delta']))
        max_i = 0
        for child in self.children[pk]:
            child_task = self.tasks[child]
            if not _starts_before(child_task[schema.Fields.ParamStart], before):
                continue
            params = child_task[schema.Fields.Parameters]
            if 'fmt' in param_values:
                cur_index = param_values['fmt'].split(" ").index("{cur}")
                cur_value = int(params.split(" ")[cur_index])
            else:
                cur_value = int(params)
            if cur_value not in task_values:
                continue
            max_i = max(max_i, task_values.index(cur_value))
        return ProgressAmount(max_i + 1, len(task_values))

    def _finished_before(self, noun, before):
        finished = self.noun_completions.get(noun)
        return finished is None or finished < before

    def _noun_completions(self, nouns):
        """{noun: the latest start of the finished tasks with it as their
        direct} for the nouns that have any"""
        if not nouns:
            return {}
        completions = {}
        for task in self._list(schema.Tables.Tasks,
                               [_in(schema.Fields.Direct, nouns)]).values():
            if not _finished(task[schema.Fields.Status]):
                continue
            start = _parse_date(task[schema.Fields.ParamStart])
            if start is None:
                continue
            noun = task[schema.Fields.Direct]
            completions[noun] = max(completions.get(noun, start), start)
        return completions

    def _query(self, table, filters, order_by=""):
        return self.client.ListRows(
            jql_pb2.ListRowsRequest(
                table=table,
                conditions=[jql_pb2.Condition(requires=filters)],
                order_by=order_by,
            ))

    def _list(self, table, filters, order_by=""):
        """The rows matching filters as {pk: {column: value}}"""
        resp = self._query(table, filters, order_by=order_by)
        primary, cmap = client_utils.list_rows_meta(resp)
        return {
            row.entries[primary].formatted: {
                column: row.entries[i].formatted
                for column, i in cmap.items()
            } for row in resp.rows
        }


_PARAMETER = re.compile(r"(\w+)\s*=\s*('[^']*'|\"[^\"]*\"|[^,]*)")


def parse_parameters(parameters):
    """A task's parameters, e.g. "freq=1, span=day, adhoc=True", as a dict
    of Python literals, falling back to strings for values that aren't
    literals, e.g. {"freq": 1, "span": "day", "adhoc": True}"""
    values = {}
    for key, value in _PARAMETER.findall(parameters):
        value = value.strip()
        try:
            values[key] = ast.literal_eval(value)
        except (ValueError, SyntaxError):
            values[key] = value
    return values


def _equal(column, value):
    return jql_pb2.Filter(column=column,
                          equal_match=jql_pb2.EqualMatch(value=value))


def _in(column, values):
    return jql_pb2.Filter(column=column,
                          in_match=jql_pb2.InMatch(values=values))


def _finished(status):
    return status not in schema.active_statuses()


def _total(progresses):
    total = ProgressAmount()
    for progress in progresses:
        total.progress += progress.progress
        total.total += progress.total
    return total


def _parse_date(value):
    try:
        return datetime.datetime.strptime(value, _DATE_FORMAT).date()
    except ValueError:
        return None


def _starts_before(start, before):
    # Tasks without a (parseable) start can't be placed in time so they're
    # always counted
    if before is None:
        return True
    start = _parse_date(start)
    return start is None or start < before
