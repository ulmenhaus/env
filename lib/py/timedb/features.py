"""Turning a feature into a project to add it.

Given a noun for a feature, e.g. "[ctx] framework for x" under "my toolset",
feature_to_project sets up

* the project: the noun itself, renamed with an "Addition of" modifier to
  "[ctx] Addition of framework for x" (with all references to it updated)
  and classed as a project (.Class = @{nouns Project})
* the feature: a new habitual noun "[ctx] framework for x" beside the
  project (under the same parent)
* the project plan: a habitual "Plan for [ctx] Addition of framework for x"
  noun with a manual feed, linked from the project with .ProjectPlan
* the goal: an "Extend my toolset with [ctx] framework for x" task under the
  current goal cycle's track task for goals, linked from the project with
  .Goal

It's idempotent: each piece is only created if it doesn't exist yet, so it
can be rerun on the original noun or on the resulting project or feature
nouns (e.g. after a failure part way through) to fill in whatever's missing.
"""

import collections

from jql import jql_pb2
from timedb import client_utils, pks, schema

ADDITION_MODIFIER = "Addition of"
PROJECT_CLASS = "@{nouns Project}"
FEED_MANUAL = "manual"
GOAL_ACTION = "Extend"
TRACK_ACTION = schema.Values.ActionTrack
TRACK_GOALS_DIRECT = "set goals"
CLASS_RELATION = ".Class"
PROJECT_PLAN_RELATION = ".ProjectPlan"
GOAL_RELATION = ".Goal"


def feature_to_project(client, pk):
    """Sets up the project for adding the feature noun with the given pk
    (see the module docstring), returning a dict of the pks of the project,
    feature, plan and goal"""
    return _FeatureToProject(client).run(pk)


class _FeatureToProject(object):

    def __init__(self, client):
        self.client = client
        self.setter = pks.PKSetter(client)
        self._parent_to_context = None

    def run(self, pk):
        project_pk = self._project(pk)
        project = self._noun(project_pk)
        feature_pk = self._feature(project)
        self._ensure_attribute(project_pk, CLASS_RELATION, PROJECT_CLASS)
        plan_pk = self._plan(project_pk)
        self._ensure_attribute(project_pk, PROJECT_PLAN_RELATION,
                               client_utils.foreign_pk(schema.Tables.Nouns, plan_pk))
        goal_pk = self._goal(project[schema.Fields.Parent], feature_pk)
        self._ensure_attribute(project_pk, GOAL_RELATION,
                               client_utils.foreign_pk(schema.Tables.Tasks, goal_pk))
        return {
            "project": project_pk,
            "feature": feature_pk,
            "plan": plan_pk,
            "goal": goal_pk,
        }

    def _project(self, pk):
        """The pk of the "Addition of" noun for the selected noun, renaming
        the selected noun to it if there isn't one yet"""
        noun = self._noun(pk)
        modifier = noun[schema.Fields.Modifier]
        if modifier == ADDITION_MODIFIER:
            # Its pk may predate the modifier, in which case it'd collide
            # with the feature's, so make sure it's up to date
            return self.setter.update_noun(pk)
        if modifier:
            raise ValueError(
                f"Expected a feature without a modifier but {pk!r} has the "
                f"modifier {modifier!r}")
        if not noun[schema.Fields.Description]:
            raise ValueError(f"Expected a feature with a description: {pk!r}")
        if not noun[schema.Fields.Parent]:
            raise ValueError(
                f"Expected a feature with a parent (to extend with it): {pk!r}")
        addition = dict(noun, **{schema.Fields.Modifier: ADDITION_MODIFIER})
        addition[schema.Fields.Context] = self._context_for(
            noun[schema.Fields.Parent])
        addition_pk = pks.pk_for_noun(addition)
        if self._exists(schema.Tables.Nouns, addition_pk):
            # The selection is the feature of an existing project
            return addition_pk
        self.client.WriteRow(
            jql_pb2.WriteRowRequest(
                table=schema.Tables.Nouns,
                pk=pk,
                fields={schema.Fields.Modifier: ADDITION_MODIFIER},
                update_only=True,
            ))
        # Renames the noun and updates all references to it
        return self.setter.update_noun(pk)

    def _feature(self, project):
        """The pk of the feature (creating it if needed): a habitual noun
        beside the project with the project's description"""
        parent = project[schema.Fields.Parent]
        feature = {
            schema.Fields.Modifier: "",
            schema.Fields.Description: project[schema.Fields.Description],
            schema.Fields.Disambiguator: project[schema.Fields.Disambiguator],
            schema.Fields.Context: self._context_for(parent),
            schema.Fields.Coordinal: "",
            schema.Fields.NounRelation: "",
            schema.Fields.Parent: parent,
            schema.Fields.Status: schema.Values.StatusHabitual,
            schema.Fields.Identifier: "",
        }
        feature_pk = pks.pk_for_noun(feature)
        if feature_pk == project[schema.Fields.Identifier]:
            raise ValueError(
                f"The feature's pk would be the project's: {feature_pk!r}")
        self._insert_if_missing(schema.Tables.Nouns, feature_pk, feature)
        return feature_pk

    def _plan(self, project_pk):
        """The pk of the project's plan (creating it if needed): a habitual
        "Plan for" noun with a manual feed alongside the other plans"""
        linked = self._attribute_values(project_pk, PROJECT_PLAN_RELATION)
        for ref in linked:
            table, plan_pk = client_utils.parse_foreign(ref)
            if table == schema.Tables.Nouns:
                return plan_pk
        parent = self._plans_parent()
        plan = {
            schema.Fields.Modifier: schema.Values.ModifierPlanFor,
            schema.Fields.Description: project_pk,
            schema.Fields.Disambiguator: "",
            schema.Fields.Context: self._context_for(parent),
            schema.Fields.Coordinal: "",
            schema.Fields.NounRelation: "",
            schema.Fields.Parent: parent,
            schema.Fields.Status: schema.Values.StatusHabitual,
            schema.Fields.Feed: FEED_MANUAL,
            schema.Fields.Identifier: "",
        }
        plan_pk = pks.pk_for_noun(plan)
        self._insert_if_missing(schema.Tables.Nouns, plan_pk, plan)
        return plan_pk

    def _plans_parent(self):
        """Where project plans live: the most common parent of the existing
        ones (or nowhere if there are none)"""
        plans = self._list(schema.Tables.Nouns, [
            _equal(schema.Fields.Modifier, schema.Values.ModifierPlanFor),
        ])
        parents = collections.Counter(
            plan[schema.Fields.Parent] for plan in plans.values()
            if plan[schema.Fields.Parent])
        if not parents:
            return ""
        return parents.most_common(1)[0][0]

    def _goal(self, parent, feature_pk):
        """The pk of the goal of extending the parent with the feature
        (creating it under the current goal cycle's track task for goals if
        needed)"""
        existing = self._list(schema.Tables.Tasks, [
            _equal(schema.Fields.Action, GOAL_ACTION),
            _equal(schema.Fields.Direct, parent),
            _equal(schema.Fields.Indirect, feature_pk),
            _in(schema.Fields.Status, schema.active_statuses()),
        ])
        if existing:
            return sorted(existing)[0]
        tracks = self._list(schema.Tables.Tasks, [
            _equal(schema.Fields.Action, TRACK_ACTION),
            _equal(schema.Fields.Direct, TRACK_GOALS_DIRECT),
            _equal(schema.Fields.Status, schema.Values.StatusHabitual),
        ])
        if len(tracks) != 1:
            raise ValueError(
                f"Expected exactly 1 habitual {TRACK_ACTION} "
                f"{TRACK_GOALS_DIRECT} task but found {len(tracks)}")
        (track_pk, track), = tracks.items()
        goal = {
            schema.Fields.Action: GOAL_ACTION,
            schema.Fields.Direct: parent,
            schema.Fields.Indirect: feature_pk,
            schema.Fields.Parameters: "",
            "Param~Span": track["Param~Span"],
            schema.Fields.ParamStart: track[schema.Fields.ParamStart],
            schema.Fields.PrimaryGoal: track_pk,
            schema.Fields.Status: schema.Values.StatusHabitual,
        }
        actions = self._list(schema.Tables.Actions, [])
        if GOAL_ACTION not in actions:
            raise ValueError(f"No {GOAL_ACTION!r} action for the goal")
        goal_pk = pks.pk_for_task(goal, actions)
        self._insert_if_missing(schema.Tables.Tasks, goal_pk, goal)
        return goal_pk

    def _ensure_attribute(self, noun_pk, relation, value):
        """Asserts the relation from the noun to the value unless it already
        is, after any existing values for the relation"""
        full_pk = client_utils.full_pk(schema.Tables.Nouns, noun_pk)
        existing = self._list(schema.Tables.Assertions, [
            _equal(schema.Fields.Relation, relation),
            _equal(schema.Fields.Arg0, full_pk),
        ])
        if any(assn[schema.Fields.Arg1] == value for assn in existing.values()):
            return
        orders = [_order(assn) for assn in existing.values()]
        fields = {
            schema.Fields.Relation: relation,
            schema.Fields.Arg0: full_pk,
            schema.Fields.Arg1: value,
            schema.Fields.Order: str(max(orders, default=-1) + 1),
        }
        self.client.WriteRow(
            jql_pb2.WriteRowRequest(
                table=schema.Tables.Assertions,
                pk=pks.pk_for_assertion(fields),
                fields=fields,
                insert_only=True,
            ))

    def _attribute_values(self, noun_pk, relation):
        full_pk = client_utils.full_pk(schema.Tables.Nouns, noun_pk)
        existing = self._list(schema.Tables.Assertions, [
            _equal(schema.Fields.Relation, relation),
            _equal(schema.Fields.Arg0, full_pk),
        ])
        return [
            assn[schema.Fields.Arg1]
            for assn in sorted(existing.values(), key=_order)
            if assn[schema.Fields.Arg1]
            and client_utils.is_foreign(assn[schema.Fields.Arg1])
        ]

    def _context_for(self, parent):
        """The context of nouns under the parent (as PKSetter.update_noun
        sets it)"""
        if self._parent_to_context is None:
            contexts = self._list(schema.Tables.Contexts, [])
            self._parent_to_context = {
                context[schema.Fields.Parent]: code
                for code, context in contexts.items()
            }
        return self._parent_to_context.get(parent, "")

    def _insert_if_missing(self, table, pk, fields):
        if self._exists(table, pk):
            return
        fields = {k: v for k, v in fields.items()
                  if k != schema.primary_for_table(table)}
        self.client.WriteRow(
            jql_pb2.WriteRowRequest(
                table=table,
                pk=pk,
                fields=fields,
                insert_only=True,
            ))

    def _exists(self, table, pk):
        return bool(self._list(table, [
            _equal(schema.primary_for_table(table), pk),
        ]))

    def _noun(self, pk):
        nouns = self._list(schema.Tables.Nouns, [
            _equal(schema.Fields.Identifier, pk),
        ])
        if pk not in nouns:
            raise ValueError(f"No such noun: {pk!r}")
        return nouns[pk]

    def _list(self, table, requires):
        request = jql_pb2.ListRowsRequest(table=table)
        if requires:
            request.conditions.append(jql_pb2.Condition(requires=requires))
        resp = self.client.ListRows(request)
        primary, cmap = client_utils.list_rows_meta(resp)
        return {
            row.entries[primary].formatted: {
                column: row.entries[i].formatted
                for column, i in cmap.items()
            }
            for row in resp.rows
        }


def _order(assn):
    try:
        return int(assn[schema.Fields.Order])
    except ValueError:
        return -1


def _equal(column, value):
    return jql_pb2.Filter(column=column,
                          equal_match=jql_pb2.EqualMatch(value=value))


def _in(column, values):
    return jql_pb2.Filter(column=column,
                          in_match=jql_pb2.InMatch(values=list(values)))
