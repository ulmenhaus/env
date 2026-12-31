"""vt.goal_builder lists the unfinished resources that make up goals, broken
down by type (following the information architecture described in
timedb.goals):

* goal: a task with a goal action (see
  schema.ProjectManagementValues.is_goal_action)
* project: a noun whose Relation is Project or a noun or task with
  .Class = @{nouns Project}
* workstream: a task referenced by a project's .Workstream (a breakdown, an
  incremental, a regularity, or any other task), or a task under the
  habitual "Track my projects & workstreams" task that isn't a project (so
  new workstreams are listed before they're linked to a project)

Projects link to their project plans (nouns) with .ProjectPlan rather than
.Workstream (see timedb.goals).

Only unfinished resources are listed: goals and projects whose status is
active (see schema.active_statuses) and workstreams whose status is active
or Pending (see schema.unfinished_statuses). Rows are always grouped by "Resource Type" since
each type has its own columns, with goals shown first unless another type is
selected.

Each row shows the derived columns "Resource Type" and Item along with

* for goals: their task's Action, Direct, Indirect, and Parameters (as
  foreign columns of actions and nouns, like those of tasks), their
  Domain, and the (unfinished) Projects that have them as a .Goal
* for projects: their Domain, Goal, ProjectPlan, and Workstream attributes
* for workstreams: their task's Action, Direct, Indirect, and Parameters
  (as for goals except that Indirect is an enum of the habit modes:
  breakdown, incrementality, and regularity, or empty for an ad-hoc task),
  their Domain, their Estimate, and the (unfinished) Projects that have
  them as a .Workstream

Since the same entry may be a resource of more than one type (e.g. a task
that is both a project and a workstream), a row's pk is the JSON encoding of
[resource type, full pk of the entry].

The table is read-only except for:

* the Action, Direct, Indirect, and Parameters columns of goals and
  workstreams, writing to which updates the task and then its pk (and the
  references to it, see pks.PKSetter.update_task) to match. A goal's action
  must stay a goal action, a workstream's indirect must be a habit mode (or
  empty), and the new pk must not be taken by another task. Changing a
  workstream's habit mode (without also writing its Parameters) replaces its
  parameters with a template of those the mode takes, set to their defaults
  (see the habit modes of jql-timedb-autofill), e.g. "freq=1, span=day, ..."
  for regularity.
* the Domain column, which is an enum of the possible domains: the active
  attention cycles' domains (the indirects of habitual "Attend" tasks) and
  the skillsets of feeds (the values of .Feed.Skillset assertions),
  deduplicated and sorted. Writing to it overwrites the value of the entry's
  .Domain assertion (a bare noun is written as a reference to it) and an
  empty value removes it.
* the Estimate column of workstreams: the number of things the workstream
  is expected to take, which is its total for progress while it's
  unfinished if it's greater than its actual total (see timedb.goals).
  Writing a whole number overwrites the value of the workstream's .Estimate
  assertion and an empty value removes it. Incrementing it adds to it (from
  0 if it has none).
* the links from projects: their Goal, ProjectPlan, and Workstream columns,
  each an enum of the candidates (unfinished goals; unfinished "Plan for"
  nouns; unfinished breakdown, incrementality, and regularity tasks; along
  with whatever is already linked) with those not linked from any project
  first. Writing a single value toggles that link on or off, writing a
  bulleted list (even of one) sets the links to exactly those listed, and
  writing an empty value removes them all (see common.toggle_attribute).
  Bare values are written as references (to tasks for goals and
  workstreams, to nouns for project plans).
* the Projects column of goals and workstreams, an enum of the unfinished
  projects (those without any link of that kind first) which writes the
  same way, except that the links are always the projects' .Goal or
  .Workstream assertions. Only links from unfinished projects are changed,
  so an empty value or a bulleted list leaves those of finished projects
  alone.

Creating a row (jql writes to the entered pk along with the selected
breakdown's Resource Type) creates

* on the project tab, a project: a habitual "Work on <pk>" task (with
  .Class = @{nouns Project}) under the habitual "Track my projects &
  workstreams" task, sharing its span and start
* on the goal tab, a placeholder goal: a habitual "Extend <pk>" task under
  the habitual "Track set goals" task, sharing its span and start
* on the workstream tab, a placeholder workstream: a habitual "Do <pk>"
  task under the habitual "Track my projects & workstreams" task, sharing
  its span and start

Placeholders are to be filled in with their Action, Direct, Indirect, and
Parameters columns. Any writable columns given along with a new row (e.g.
from a filter) are written too.
"""

import json

from timedb import client_utils, pks, schema
from timedb.virtual_gateway import common

from jql import jql_pb2, jql_pb2_grpc, macro

TABLE_NAME = "vt.goal_builder"

TYPE_COLUMN = "Resource Type"
ITEM_COLUMN = "Item"
PROJECTS_COLUMN = "Projects"

TYPE_GOAL = "goal"
TYPE_PROJECT = "project"
TYPE_WORKSTREAM = "workstream"
TYPES = (TYPE_GOAL, TYPE_PROJECT, TYPE_WORKSTREAM)

DOMAIN_FIELD = "Domain"
ESTIMATE_FIELD = "Estimate"
GOAL_FIELD = "Goal"
WORKSTREAM_FIELD = "Workstream"
PROJECT_PLAN_FIELD = "ProjectPlan"

# The attribute columns shown for each type of resource. They're always
# included, even when an item doesn't have them, so that each type's columns
# are consistent.
SHOWN_ATTRIBUTES = {
    TYPE_GOAL: [DOMAIN_FIELD],
    TYPE_PROJECT: [DOMAIN_FIELD, GOAL_FIELD, PROJECT_PLAN_FIELD, WORKSTREAM_FIELD],
    TYPE_WORKSTREAM: [DOMAIN_FIELD, ESTIMATE_FIELD],
}

PROJECT_RELATION = "Project"
PROJECT_CLASS = "@{nouns Project}"

# Attention cycles are habitual tasks with this action whose indirect is the
# domain they attend to
ATTENTION_CYCLE_ACTION = "Attend"
FEED_SKILLSET_RELATION = ".Feed.Skillset"

# The links from projects, each to the table of what it references
LINK_TABLES = {
    GOAL_FIELD: schema.Tables.Tasks,
    PROJECT_PLAN_FIELD: schema.Tables.Nouns,
    WORKSTREAM_FIELD: schema.Tables.Tasks,
}
# The link from projects that each type's Projects column writes
PROJECTS_LINK = {
    TYPE_GOAL: GOAL_FIELD,
    TYPE_WORKSTREAM: WORKSTREAM_FIELD,
}

# The columns each type of resource may write (see the module docstring)
WRITABLE_FIELDS = {
    TYPE_GOAL: {DOMAIN_FIELD, PROJECTS_COLUMN},
    TYPE_PROJECT: {DOMAIN_FIELD, GOAL_FIELD, PROJECT_PLAN_FIELD, WORKSTREAM_FIELD},
    TYPE_WORKSTREAM: {DOMAIN_FIELD, ESTIMATE_FIELD, PROJECTS_COLUMN},
}
# The columns of goals that are those of their tasks, and the tables of the
# foreign ones (matching the tasks table's schema)
TASK_COLUMNS = [
    schema.Fields.Action, schema.Fields.Direct, schema.Fields.Indirect,
    schema.Fields.Parameters
]
TASK_FOREIGN_TABLES = {
    schema.Fields.Action: schema.Tables.Actions,
    schema.Fields.Direct: schema.Tables.Nouns,
    schema.Fields.Indirect: schema.Tables.Nouns,
}
WRITABLE_FIELDS[TYPE_GOAL] |= set(TASK_COLUMNS)
WRITABLE_FIELDS[TYPE_WORKSTREAM] |= set(TASK_COLUMNS)
TASK_TYPES = (TYPE_GOAL, TYPE_WORKSTREAM)

# The habit modes a workstream may have (an empty indirect being an ad-hoc
# task) and a template of the parameters each takes, set to the defaults of
# the corresponding habit mode of jql-timedb-autofill
HABIT_MODE_PARAMETERS = {
    "breakdown": "level=1, depth=1, cap=None, order=lexical, implements='', cls=''",
    "incrementality": "start=0, end=0, delta=1, success=1, fail=None, fmt='{cur}', sched=None",
    "regularity": "freq=1, span=day, sched=None, adhoc=False",
}
HABIT_MODES = sorted(HABIT_MODE_PARAMETERS)
# The values of Indirect for the types for which it's an enum
INDIRECT_VALUES = {TYPE_WORKSTREAM: [""] + HABIT_MODES}

# Nouns with this modifier are project plans
PROJECT_PLAN_MODIFIER = schema.Values.ModifierPlanFor

# New projects are "Work on <description>" tasks under the track task for
# projects, new goals "Extend <description>" tasks under the one for goals,
# and new workstreams "Do <description>" tasks under the one for projects
PROJECT_ACTION = schema.ProjectManagementValues.ActionWorkOnProject
PLACEHOLDER_GOAL_ACTION = schema.ProjectManagementValues.GoalActions[0]
PLACEHOLDER_WORKSTREAM_ACTION = "Do"
TRACK_ACTION = "Track"
TRACK_PROJECTS_DIRECT = "my projects & workstreams"
TRACK_GOALS_DIRECT = "set goals"
# The action and track task (by its direct) of each type that can be created
CREATED_AS = {
    TYPE_GOAL: (PLACEHOLDER_GOAL_ACTION, TRACK_GOALS_DIRECT),
    TYPE_PROJECT: (PROJECT_ACTION, TRACK_PROJECTS_DIRECT),
    TYPE_WORKSTREAM: (PLACEHOLDER_WORKSTREAM_ACTION, TRACK_PROJECTS_DIRECT),
}


class GoalBuilderBackend(jql_pb2_grpc.JQLServicer):

    def __init__(self, client):
        super().__init__()
        self.client = client

    def ListRows(self, request, context):
        request = _with_type_grouping(request)
        selected, = [
            grouping.selected for grouping in request.group_by.groupings
            if grouping.field == TYPE_COLUMN
        ]
        rows, links = self._query()
        foreign_tables = dict(TASK_FOREIGN_TABLES)
        values = {}
        if selected == TYPE_WORKSTREAM:
            # A workstream's indirect is its habit mode rather than a noun
            del foreign_tables[schema.Fields.Indirect]
            values[schema.Fields.Indirect] = INDIRECT_VALUES[TYPE_WORKSTREAM]
        response = common.list_rows(
            TABLE_NAME,
            rows,
            request,
            values=dict(values, **{
                DOMAIN_FIELD: self._domain_values(),
                GOAL_FIELD: _unlinked_first(links.goals, links.linked[GOAL_FIELD]),
                PROJECT_PLAN_FIELD: _unlinked_first(
                    self._project_plan_candidates(links.linked[PROJECT_PLAN_FIELD]),
                    links.linked[PROJECT_PLAN_FIELD]),
                WORKSTREAM_FIELD: _unlinked_first(
                    self._workstream_candidates(links.linked[WORKSTREAM_FIELD]),
                    links.linked[WORKSTREAM_FIELD]),
                PROJECTS_COLUMN: _unlinked_first(
                    links.projects,
                    links.linking.get(PROJECTS_LINK.get(selected), set())),
            }),
            foreign_tables=foreign_tables,
            field_order=[ITEM_COLUMN] + TASK_COLUMNS + [
                DOMAIN_FIELD, ESTIMATE_FIELD, GOAL_FIELD, PROJECT_PLAN_FIELD,
                WORKSTREAM_FIELD, PROJECTS_COLUMN
            ],
        )
        _with_every_type(response, selected)
        return response

    def GetRow(self, request, context):
        rows, _ = self._query()
        if request.pk not in rows:
            raise ValueError("Unknown row", request.pk)
        return common.return_row(TABLE_NAME, rows[request.pk])

    def WriteRow(self, request, context):
        if not request.update_only and not _is_existing_row(request.pk):
            if ITEM_COLUMN in request.fields:
                # jql duplicates a row by writing all of its values (including
                # its Item) to a new pk
                raise NotImplementedError(
                    f"{TABLE_NAME} does not support duplicating rows yet")
            self._create_resource(request)
            return jql_pb2.WriteRowResponse()
        resource_type, full_pk = _parse_row_pk(request.pk)
        self._write_fields(resource_type, full_pk, dict(request.fields))
        return jql_pb2.WriteRowResponse()

    def DeleteRow(self, request, context):
        raise NotImplementedError(f"{TABLE_NAME} is read-only for now")

    def IncrementEntry(self, request, context):
        """Cycles a workstream's Indirect through its habit modes (as
        writing it would, see the module docstring) or adds to its
        Estimate"""
        resource_type, full_pk = _parse_row_pk(request.pk)
        if (resource_type, request.column) == (TYPE_WORKSTREAM, ESTIMATE_FIELD):
            fields, _ = client_utils.get_fields_for_items(
                self.client, "", [full_pk], fields=[ESTIMATE_FIELD])
            current = (fields.get(full_pk, {}).get(ESTIMATE_FIELD) or [""])[0]
            estimate = max(0, int(_as_estimate(current) or 0) + request.amount)
            self._write_fields(resource_type, full_pk,
                               {ESTIMATE_FIELD: str(estimate) if estimate else ""})
            return jql_pb2.IncrementEntryResponse()
        if (resource_type, request.column) != (TYPE_WORKSTREAM,
                                               schema.Fields.Indirect):
            raise NotImplementedError(
                f"{TABLE_NAME} only supports incrementing the "
                f"{schema.Fields.Indirect} and {ESTIMATE_FIELD} of workstreams")
        table, pk = client_utils.parse_full_pk(full_pk)
        tasks = self._list(table, [_equal(schema.Fields.UDescription, pk)])
        if pk not in tasks:
            raise ValueError("Unknown task", pk)
        modes = INDIRECT_VALUES[TYPE_WORKSTREAM]
        current = tasks[pk][schema.Fields.Indirect]
        index = modes.index(current) if current in modes else 0
        self._write_fields(resource_type, full_pk, {
            schema.Fields.Indirect:
            modes[(index + request.amount) % len(modes)]
        })
        return jql_pb2.IncrementEntryResponse()

    def _write_fields(self, resource_type, full_pk, fields):
        """Writes the columns of a resource (see the module docstring)"""
        unwritable = set(fields) - WRITABLE_FIELDS[resource_type]
        if unwritable:
            raise NotImplementedError(
                f"{TABLE_NAME} does not support writing {sorted(unwritable)} "
                f"for a {resource_type}")
        task_fields = {
            field: fields.pop(field)
            for field in TASK_COLUMNS if field in fields
        }
        if task_fields:
            full_pk = self._write_task(resource_type, full_pk, task_fields)
        attributes = [field for field in fields if field != PROJECTS_COLUMN]
        _, assn_pks = client_utils.get_fields_for_items(
            self.client, "", [full_pk],
            fields=attributes) if attributes else ({}, {full_pk: {}})
        for field, value in fields.items():
            existing = assn_pks[full_pk].get(field, [])
            if field == DOMAIN_FIELD:
                common.overwrite_attribute(self.client, full_pk, field,
                                           _as_noun_ref(value), existing)
            elif field == ESTIMATE_FIELD:
                common.overwrite_attribute(self.client, full_pk, field,
                                           _as_estimate(value), existing)
            elif field == PROJECTS_COLUMN:
                self._write_projects(PROJECTS_LINK[resource_type], full_pk, value)
            else:
                common.toggle_attribute(
                    self.client, full_pk, field,
                    _as_refs(LINK_TABLES[field], value), existing)

    def _write_task(self, resource_type, full_pk, fields):
        """Writes the fields of a goal's or workstream's task and updates its
        pk to match, returning the new full pk"""
        table, pk = client_utils.parse_full_pk(full_pk)
        if table != schema.Tables.Tasks:
            raise ValueError("Not a task", full_pk)
        tasks = self._list(schema.Tables.Tasks, [_equal(schema.Fields.UDescription, pk)])
        if pk not in tasks:
            raise ValueError("Unknown task", pk)
        old = tasks[pk]
        fields = dict(fields)
        indirect = fields.get(schema.Fields.Indirect, old[schema.Fields.Indirect])
        if resource_type == TYPE_WORKSTREAM:
            if indirect and indirect not in HABIT_MODE_PARAMETERS:
                raise ValueError("Workstreams must have a habit mode (or none)",
                                 HABIT_MODES)
            if (indirect != old[schema.Fields.Indirect] and
                    schema.Fields.Parameters not in fields):
                fields[schema.Fields.Parameters] = HABIT_MODE_PARAMETERS.get(
                    indirect, "")
        task = dict(old, **fields)
        if (resource_type == TYPE_GOAL and
                not schema.ProjectManagementValues.is_goal_action(
                    task[schema.Fields.Action])):
            raise ValueError("Goals must have a goal action",
                             schema.ProjectManagementValues.GoalActions)
        new_pk = pks.pk_for_task(task, self._actions())
        if new_pk != pk and self._list(
                schema.Tables.Tasks, [_equal(schema.Fields.UDescription, new_pk)]):
            raise ValueError("Task already exists", new_pk)
        self.client.WriteRow(
            jql_pb2.WriteRowRequest(
                table=schema.Tables.Tasks,
                pk=pk,
                fields=fields,
                update_only=True,
            ))
        new_pk = pks.PKSetter(self.client).update_task(pk)
        return client_utils.full_pk(schema.Tables.Tasks, new_pk)

    def _actions(self):
        resp = self.client.ListRows(
            jql_pb2.ListRowsRequest(table=schema.Tables.Actions))
        return macro.protos_to_dict(resp.columns, resp.rows)

    def _write_projects(self, field, full_pk, value):
        """Toggles (or, given a bulleted list or an empty value, sets) the
        unfinished projects whose field (Goal or Workstream) links to the
        resource"""
        ref = _foreign(full_pk)
        toggle = bool(value) and not value.startswith("* ")
        listed = {
            client_utils.strip_foreign(_as_ref(schema.Tables.Tasks, project))
            for project in ([value] if toggle else common.from_bulleted_list(value))
        }
        projects = sorted(self._unfinished_projects({}))
        unknown = listed - set(projects)
        if unknown:
            raise ValueError("Not unfinished projects", sorted(unknown))
        _, assn_pks = client_utils.get_fields_for_items(
            self.client, "", projects, fields=[field])
        for project in projects:
            existing = assn_pks.get(project, {}).get(field, [])
            linked = any(current == ref for _, current in existing)
            if toggle:
                change = project in listed
            else:
                change = linked != (project in listed)
            if change:
                common.toggle_attribute(self.client, project, field, ref,
                                        existing)

    def _query(self):
        """The rows of the table along with how projects link to things"""
        statuses = {}  # full pk -> status, for every resource
        goal_tasks = {}  # full pk -> the goal's task
        goals = self._unfinished_goals(statuses, goal_tasks)
        projects = self._unfinished_projects(statuses)
        project_links = self._list(schema.Tables.Assertions, [
            _in(schema.Fields.Arg0, projects),
            _in(schema.Fields.Relation, [f".{field}" for field in LINK_TABLES]),
        ], order_by=schema.Fields.Order) if projects else {}
        # The projects that reference each goal and workstream (by full pk)
        goal_projects, workstream_projects = {}, {}
        links = _Links(goals=[_foreign(pk) for pk in goals],
                       projects=[_foreign(pk) for pk in projects])
        for assn in project_links.values():
            ref = assn[schema.Fields.Arg1]
            if not ref or not client_utils.is_foreign(ref):
                continue
            field = assn[schema.Fields.Relation][1:]
            links.linked[field].add(ref)
            links.linking[field].add(_foreign(assn[schema.Fields.Arg0]))
            if field == PROJECT_PLAN_FIELD:
                continue
            referenced = client_utils.strip_foreign(ref)
            by_type = (goal_projects if field == GOAL_FIELD
                       else workstream_projects)
            by_type.setdefault(referenced, [])
            project_ref = _foreign(assn[schema.Fields.Arg0])
            if project_ref not in by_type[referenced]:
                by_type[referenced].append(project_ref)
        task_rows = dict(goal_tasks)  # full pk -> task, of goals and workstreams
        workstreams = self._unfinished_workstreams(
            list(workstream_projects), set(projects), statuses, task_rows)

        resources = ([(TYPE_GOAL, pk) for pk in goals] +
                     [(TYPE_PROJECT, pk) for pk in projects] +
                     [(TYPE_WORKSTREAM, pk) for pk in workstreams])
        full_pks = list(dict.fromkeys(pk for _, pk in resources))
        fields, _ = client_utils.get_fields_for_items(
            self.client, "", full_pks,
            fields=[DOMAIN_FIELD, ESTIMATE_FIELD, GOAL_FIELD, PROJECT_PLAN_FIELD,
                    WORKSTREAM_FIELD]
        ) if full_pks else ({}, {})

        rows = {}
        for resource_type, full_pk in resources:
            attrs = fields.get(full_pk, {})
            row = {
                field: [value for value in attrs.get(field, []) if value]
                for field in SHOWN_ATTRIBUTES[resource_type]
            }
            # The derived columns are set last so that they take precedence
            # over any attribute of the same name
            pk = json.dumps([resource_type, full_pk])
            row.update({
                "_pk": [pk],
                TYPE_COLUMN: [resource_type],
                ITEM_COLUMN: [_foreign(full_pk)],
            })
            if resource_type in TASK_TYPES:
                for field in TASK_COLUMNS:
                    value = task_rows[full_pk][field]
                    row[field] = [value] if value else []
            if resource_type == TYPE_GOAL:
                row[PROJECTS_COLUMN] = goal_projects.get(full_pk, [])
            elif resource_type == TYPE_WORKSTREAM:
                row[PROJECTS_COLUMN] = workstream_projects.get(full_pk, [])
            rows[pk] = row
        return rows, links

    def _create_resource(self, request):
        """Creates the resource for a new row (see the module docstring)
        returning its full pk"""
        fields = dict(request.fields)
        resource_type = fields.pop(TYPE_COLUMN, "") or TYPE_GOAL
        if resource_type not in TYPES:
            raise ValueError("Unknown resource type", resource_type)
        if resource_type not in CREATED_AS:
            raise NotImplementedError(
                f"{TABLE_NAME} does not yet support creating resources of type "
                f"{resource_type!r}")
        unwritable = set(fields) - WRITABLE_FIELDS[resource_type]
        if unwritable:
            raise NotImplementedError(
                f"{TABLE_NAME} does not support setting {sorted(unwritable)} "
                "on new resources")
        full_pk = self._create_task(resource_type, request.pk)
        self._write_fields(resource_type, full_pk, fields)
        return full_pk

    def _create_task(self, resource_type, description):
        """Creates the task for a new project ("Work on <description>",
        classed as a project) or goal ("Extend <description>") under the
        track task for its type, returning its full pk"""
        action, track_direct = CREATED_AS[resource_type]
        description = description.strip()
        for prefix in (f"{action} on ", f"{action} "):
            if description.startswith(prefix):
                description = description[len(prefix):]
                break
        if not description:
            raise ValueError(f"A new {resource_type} needs a description")
        tracks = self._list(schema.Tables.Tasks, [
            _equal(schema.Fields.Action, TRACK_ACTION),
            _equal(schema.Fields.Direct, track_direct),
            _equal(schema.Fields.Status, schema.Values.StatusHabitual),
        ])
        if len(tracks) != 1:
            raise ValueError(
                f"Expected exactly 1 habitual {TRACK_ACTION} "
                f"{track_direct} task but found {len(tracks)}")
        (track_pk, track), = tracks.items()
        task = {
            schema.Fields.Action: action,
            schema.Fields.Direct: description,
            schema.Fields.Indirect: "",
            schema.Fields.Parameters: "",
            "Param~Span": track["Param~Span"],
            schema.Fields.ParamStart: track[schema.Fields.ParamStart],
            schema.Fields.PrimaryGoal: track_pk,
            schema.Fields.Status: schema.Values.StatusHabitual,
        }
        actions = self._actions()
        if action not in actions:
            raise ValueError(f"No {action!r} action for new {resource_type}s")
        pk = pks.pk_for_task(task, actions)
        # Writes are upserts so guard against clobbering an existing task
        if self._list(schema.Tables.Tasks, [_equal(schema.Fields.UDescription, pk)]):
            raise ValueError("Task already exists", pk)
        self.client.WriteRow(
            jql_pb2.WriteRowRequest(
                table=schema.Tables.Tasks,
                pk=pk,
                fields=task,
                insert_only=True,
            ))
        full_pk = client_utils.full_pk(schema.Tables.Tasks, pk)
        if resource_type == TYPE_PROJECT:
            common.insert_attribute(self.client, full_pk, "Class",
                                    PROJECT_CLASS, 0)
        return full_pk

    def _domain_values(self):
        """The possible domains (as noun references): those of the active
        attention cycles and the skillsets of feeds, deduplicated and sorted"""
        cycles = self._list(schema.Tables.Tasks, [
            _equal(schema.Fields.Action, ATTENTION_CYCLE_ACTION),
            _equal(schema.Fields.Status, schema.Values.StatusHabitual),
        ])
        skillsets = self._list(schema.Tables.Assertions, [
            _equal(schema.Fields.Relation, FEED_SKILLSET_RELATION),
        ])
        domains = {
            _as_noun_ref(cycle[schema.Fields.Indirect])
            for cycle in cycles.values()
        } | {
            _as_noun_ref(assn[schema.Fields.Arg1])
            for assn in skillsets.values()
        }
        return sorted(domain for domain in domains if domain)

    def _project_plan_candidates(self, linked):
        """The project plans that may be linked (as references): unfinished
        "Plan for" nouns and those already linked"""
        nouns = self._list(schema.Tables.Nouns, [
            _equal(schema.Fields.Modifier, PROJECT_PLAN_MODIFIER),
            _in(schema.Fields.Status, schema.active_statuses()),
        ])
        candidates = {client_utils.foreign_pk(schema.Tables.Nouns, pk) for pk in nouns}
        return sorted(candidates | linked)

    def _workstream_candidates(self, linked):
        """The workstreams that may be linked (as references): unfinished
        breakdown, incrementality, and regularity tasks and those already
        linked"""
        tasks = self._list(schema.Tables.Tasks, [
            _in(schema.Fields.Indirect, HABIT_MODES),
            _in(schema.Fields.Status, schema.unfinished_statuses()),
        ])
        candidates = {client_utils.foreign_pk(schema.Tables.Tasks, pk) for pk in tasks}
        return sorted(candidates | linked)

    def _unfinished_goals(self, statuses, goal_tasks):
        """The full pks of the unfinished goals"""
        tasks = self._list(schema.Tables.Tasks, [
            _in(schema.Fields.Action, schema.ProjectManagementValues.GoalActions),
            _in(schema.Fields.Status, schema.active_statuses()),
        ])
        full_pks = []
        for pk, task in tasks.items():
            full_pk = client_utils.full_pk(schema.Tables.Tasks, pk)
            statuses[full_pk] = task[schema.Fields.Status]
            goal_tasks[full_pk] = task
            full_pks.append(full_pk)
        return full_pks

    def _unfinished_projects(self, statuses):
        """The full pks of the unfinished projects: project nouns and nouns
        and tasks classed as projects"""
        full_pks = []
        nouns = self._list(schema.Tables.Nouns, [
            _equal(schema.Fields.NounRelation, PROJECT_RELATION),
            _in(schema.Fields.Status, schema.active_statuses()),
        ])
        for pk, noun in nouns.items():
            full_pk = client_utils.full_pk(schema.Tables.Nouns, pk)
            statuses[full_pk] = noun[schema.Fields.Status]
            full_pks.append(full_pk)
        classed = self._list(schema.Tables.Assertions, [
            _equal(schema.Fields.Relation, ".Class"),
            _equal(schema.Fields.Arg1, PROJECT_CLASS),
        ])
        classed_pks = [
            client_utils.parse_full_pk(assn[schema.Fields.Arg0])
            for assn in classed.values()
        ]
        noun_pks = [
            pk for table, pk in classed_pks
            if table == schema.Tables.Nouns and
            client_utils.full_pk(table, pk) not in statuses
        ]
        if noun_pks:
            classed_nouns = self._list(schema.Tables.Nouns, [
                _in(schema.Fields.Identifier, noun_pks),
                _in(schema.Fields.Status, schema.active_statuses()),
            ])
            for pk, noun in classed_nouns.items():
                full_pk = client_utils.full_pk(schema.Tables.Nouns, pk)
                statuses[full_pk] = noun[schema.Fields.Status]
                full_pks.append(full_pk)
        task_pks = [
            pk for table, pk in classed_pks
            if table == schema.Tables.Tasks
        ]
        if task_pks:
            tasks = self._list(schema.Tables.Tasks, [
                _in(schema.Fields.UDescription, task_pks),
                _in(schema.Fields.Status, schema.active_statuses()),
            ])
            for pk, task in tasks.items():
                full_pk = client_utils.full_pk(schema.Tables.Tasks, pk)
                statuses[full_pk] = task[schema.Fields.Status]
                full_pks.append(full_pk)
        return full_pks

    def _unfinished_workstreams(self, referenced, projects, statuses,
                                task_rows):
        """The full pks of the unfinished workstreams: those among the
        referenced (full pks) in the order they're referenced and then the
        tasks under the track task for projects that aren't projects"""
        referenced_pks = [
            pk for table, pk in map(client_utils.parse_full_pk, referenced)
            if table == schema.Tables.Tasks
        ]
        tasks = self._list(schema.Tables.Tasks, [
            _in(schema.Fields.UDescription, referenced_pks),
            _in(schema.Fields.Status, schema.unfinished_statuses()),
        ]) if referenced_pks else {}
        tracks = self._list(schema.Tables.Tasks, [
            _equal(schema.Fields.Action, TRACK_ACTION),
            _equal(schema.Fields.Direct, TRACK_PROJECTS_DIRECT),
            _equal(schema.Fields.Status, schema.Values.StatusHabitual),
        ])
        tracked = self._list(schema.Tables.Tasks, [
            _in(schema.Fields.PrimaryGoal, tracks),
            _in(schema.Fields.Status, schema.unfinished_statuses()),
        ]) if tracks else {}
        order = {full_pk: i for i, full_pk in enumerate(referenced)}
        full_pks = []
        for pk, task in sorted(tasks.items(), key=lambda item: order[
                client_utils.full_pk(schema.Tables.Tasks, item[0])]):
            full_pks.append(client_utils.full_pk(schema.Tables.Tasks, pk))
            task_rows[full_pks[-1]] = task
        for pk, task in tracked.items():
            full_pk = client_utils.full_pk(schema.Tables.Tasks, pk)
            if full_pk in projects or full_pk in full_pks:
                continue
            full_pks.append(full_pk)
            task_rows[full_pk] = task
        for full_pk in full_pks:
            statuses[full_pk] = task_rows[full_pk][schema.Fields.Status]
        return full_pks

    def _list(self, table, filters, order_by=""):
        """The rows matching filters as {pk: {column: value}}"""
        resp = self.client.ListRows(
            jql_pb2.ListRowsRequest(
                table=table,
                conditions=[jql_pb2.Condition(requires=filters)],
                order_by=order_by,
            ))
        primary, cmap = client_utils.list_rows_meta(resp)
        return {
            row.entries[primary].formatted: {
                column: row.entries[i].formatted
                for column, i in cmap.items()
            } for row in resp.rows
        }


class _Links:
    """How the unfinished projects link to things: the references of the
    unfinished goals and projects, the references linked by each of the
    project fields, and the projects with a link of each field"""

    def __init__(self, goals, projects):
        self.goals = goals
        self.projects = projects
        self.linked = {field: set() for field in LINK_TABLES}
        self.linking = {field: set() for field in LINK_TABLES}


def _unlinked_first(refs, linked):
    """The references with those not in linked first (keeping their order
    otherwise)"""
    return sorted(refs, key=lambda ref: ref in linked)


def _as_refs(table, value):
    """The value (a single value or a bulleted list of them) with bare values
    as references to entries of table"""
    if not value:
        return value
    if value.startswith("* "):
        return "* " + "\n* ".join(
            _as_ref(table, item) for item in common.from_bulleted_list(value))
    return _as_ref(table, value)


def _as_ref(table, value):
    if not value or client_utils.is_foreign(value):
        return value
    return client_utils.foreign_pk(table, value)


def _equal(column, value):
    return jql_pb2.Filter(column=column,
                          equal_match=jql_pb2.EqualMatch(value=value))


def _in(column, values):
    return jql_pb2.Filter(column=column,
                          in_match=jql_pb2.InMatch(values=list(values)))


def _parse_row_pk(pk):
    """The resource type and full pk of a row's pk"""
    try:
        resource_type, full_pk = json.loads(pk)
    except (ValueError, TypeError):
        raise ValueError("Unknown row", pk)
    if resource_type not in TYPES:
        raise ValueError("Unknown row", pk)
    return resource_type, full_pk


def _is_existing_row(pk):
    """Whether the pk is that of a listed row (as opposed to a pk entered for
    a new row): the JSON encoding of [resource type, full pk]"""
    try:
        resource_type, _ = json.loads(pk)
    except (ValueError, TypeError):
        return False
    return resource_type in TYPES


def _as_estimate(value):
    """An estimate as written to its assertion: a whole number (or empty)"""
    value = value.strip()
    if value and not (value.isdigit()):
        raise ValueError("Estimates must be whole numbers", value)
    return str(int(value)) if value else ""


def _as_noun_ref(value):
    """The value as a reference to a noun, e.g. "my sciences" ->
    "@{nouns my sciences}", leaving references (and empty values) as they
    are"""
    if not value or client_utils.is_foreign(value):
        return value
    return client_utils.foreign_pk(schema.Tables.Nouns, value)


def _foreign(full_pk):
    table, pk = client_utils.parse_full_pk(full_pk)
    return client_utils.foreign_pk(table, pk)


def _with_every_type(response, selected):
    """Gives the response's type grouping a tab for every type, even those
    without any resources. If the selected type has none, the grouping falls
    back to listing another type's rows so they're removed."""
    for grouping in response.groupings:
        if grouping.field != TYPE_COLUMN:
            continue
        for resource_type in TYPES:
            if resource_type not in grouping.values:
                grouping.values[resource_type] = 0
        if grouping.selected != selected:
            grouping.selected = selected
            del response.rows[:]
            response.total = 0
        return


def _with_type_grouping(request):
    """Returns a copy of the request whose first grouping is by type, since
    this table only supports listing resources broken down by type. Unless
    another type is selected, goals are shown first since they're what the
    other types build towards."""
    grouped = jql_pb2.ListRowsRequest()
    grouped.CopyFrom(request)
    groupings = list(grouped.group_by.groupings)
    for grouping in groupings:
        if grouping.field == TYPE_COLUMN:
            if not grouping.selected:
                grouping.selected = TYPE_GOAL
            return grouped
    del grouped.group_by.groupings[:]
    grouped.group_by.groupings.extend([
        jql_pb2.RequestedGrouping(field=TYPE_COLUMN, selected=TYPE_GOAL)
    ] + groupings)
    return grouped
