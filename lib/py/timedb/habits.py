"""Queries and calculations for habits: tasks with "regularity" as their
indirect whose children are the habit's individual occurrences."""

import collections
import datetime

from jql import jql_pb2
from timedb import client_utils, schema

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
