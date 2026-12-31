import collections
import json

from timedb import goals, habits, pks, schema
from timedb.virtual_gateway import common
from timedb import client_utils
from timedb.virtual_gateway.practices import PracticesBackend

from jql import jql_pb2, jql_pb2_grpc


CLASS_COLUMN = "A Class"
INDIRECT_COLUMN = "Indirect"


def _with_class_grouping(request):
    """Returns a copy of the request whose first grouping is by class since
    the review's entries (stats, habits, workstreams, projects, and goals)
    don't make sense listed together"""
    grouped = jql_pb2.ListRowsRequest()
    grouped.CopyFrom(request)
    groupings = list(grouped.group_by.groupings)
    if any(grouping.field == CLASS_COLUMN for grouping in groupings):
        return grouped
    del grouped.group_by.groupings[:]
    grouped.group_by.groupings.extend(
        [jql_pb2.RequestedGrouping(field=CLASS_COLUMN)] + groupings)
    return grouped


class ReviewBackend(jql_pb2_grpc.JQLServicer):

    def __init__(self, client):
        super().__init__()
        self.client = client
        self.practices_backend = PracticesBackend(client)

    def ListRows(self, request, context):
        # TODO support setting this via filter so I can review any cycle
        # TODO all entries need attention cycles
        ancestor_pk = habits.query_active_cycle_pk(self.client)
        descendants = habits.query_descendants(self.client, ancestor_pk)
        primary, cmap = client_utils.list_rows_meta(descendants)
        task_pks = [row.entries[primary].formatted for row in descendants.rows]
        fields, _ = client_utils.get_fields_for_items_by_pk(self.client,
                                                schema.Tables.Tasks, task_pks)
        rows = {}
        progress = goals.Progress(self.client, descendants)
        workstreams, project2progress, goal2progress = progress.calculate()
        rows.update(self._workstream_entries(progress, workstreams))
        indirects = {
            row.entries[primary].formatted:
            row.entries[cmap[schema.Fields.Indirect]].formatted
            for row in descendants.rows
        }
        statuses = {
            row.entries[primary].formatted:
            row.entries[cmap[schema.Fields.Status]].formatted
            for row in descendants.rows
        }
        # Satisfied workstreams, projects, and goals are shown in bold
        satisfied = {
            f"@{{{workstream}}}"
            for workstream in workstreams
            if progress.status(workstream) == schema.Values.StatusSatisfied
        } | {
            project for project in project2progress
            if progress.status(project) == schema.Values.StatusSatisfied
        } | {
            goal for goal in goal2progress
            if statuses.get(goal) == schema.Values.StatusSatisfied
        }
        rows.update(
            self._project_and_goal_entries(project2progress, goal2progress,
                                           fields, indirects))
        rows.update(self._habit_entries(descendants))
        rows.update(self._stat_entries(descendants, fields))
        return common.list_rows(
            'vt.review',
            rows,
            _with_class_grouping(request),
            foreign_tables={INDIRECT_COLUMN: schema.Tables.Nouns},
            bold_rows=satisfied)

    def _stat_entries(self, tasks, fields):
        primary, cmap = client_utils.list_rows_meta(tasks)
        captured_fields = [
            "Motivation", "Source", "Towards", "Area", "Genre", "Attendee"
        ]
        task_fields = [schema.Fields.Action, schema.Fields.Direct]
        track_tasks = [
            task for task in tasks.rows
            if task.entries[cmap[schema.Fields.Action]].formatted == 'Track'
            and task.entries[cmap[schema.Fields.Direct]].formatted == 'my life events & practices'
            and task.entries[cmap[schema.Fields.Indirect]].formatted == ''
        ]
        if len(track_tasks) != 1:
            raise ValueError(f"expected exactly one track task in this cycle but had {len(track_tasks)}")
        track_task, = track_tasks
        task2children = collections.defaultdict(list)
        for task in tasks.rows:
            parent = task.entries[cmap[schema.Fields.PrimaryGoal]].formatted
            task2children[parent].append(task)
        skillset2stats = collections.defaultdict(lambda : collections.defaultdict(collections.Counter))
        for initiative in task2children[track_task.entries[primary].formatted]:
            initiative_pk = initiative.entries[primary].formatted
            attrs = fields[initiative_pk]
            for skillset in attrs["Skillset"]:
                if skillset and client_utils.is_foreign(skillset):
                    skillset = client_utils.parse_foreign(skillset)[1]
                stats = skillset2stats[skillset]
                count = 1
                for field in captured_fields:
                    values = attrs[field] or ["None"]
                    for value in values:
                        stats[field][value] += count
                for field in task_fields:
                    value = initiative.entries[cmap[field]].formatted or "None"
                    stats[field][value] += count
        # Only attributes are needed here so skip the (expensive) timing columns
        all_practices = self.practices_backend.query_practices(include_timing=False)
        for practice in all_practices.values():
            if practice['Towards'] != [schema.Values.TowardsSomethingRegular]:
                continue
            for foreign_skillset in practice['Skillset']:
                if not foreign_skillset:
                    continue
                _, skillset = client_utils.parse_foreign(foreign_skillset)
                stats = skillset2stats[skillset]
                for field in captured_fields + task_fields:
                    for value in practice.get(field, []):
                        stats[field][value] += 0
        rows = {}
        pk = 0
        for skillset, stats in skillset2stats.items():
            for by, values in stats.items():
                total = sum(values.values())
                for value, count in values.items():
                    as_progress = ProgressAmount(count, total)
                    pk += 1
                    rows[str(pk)] = {
                        "_pk": [str(pk)],
                        "A Skillset": [skillset],
                        "A Class": ["Stat"],
                        "By": [by],
                        "Description": [value],
                        "Number": [str(count)],
                        "Total": [str(total)],
                        "Z %": [
                            f"{(str(as_progress.percentage()) + '%').ljust(5)} {as_progress.bar()}"
                        ],
                    }
        return rows

    def _habit_entries(self, tasks):
        rows = {}
        for habit_pk, rate in habits.success_rates(tasks).items():
            success_rate = rate.percentage
            success_rate_str = f"\033[32m{success_rate}%\033[0m"  # green colored
            if success_rate < 100:
                # TODO would be good to color this based on a custom value for expected success rate
                success_rate_str = f"\033[31m{success_rate}%\033[0m"  # red colored
            rows[habit_pk] = {
                "_pk": [habit_pk],
                "A Class": ["Habit"],
                # TODO full pk not necessary here - remove params, span, indirect
                "Description": [habit_pk],
                "Successes": [str(rate.successes)],
                "Total": [str(rate.total)],
                # TODO would be good to support a "hit rate" based on how frequently the habit
                # is expected to happen
                "Z Success Rate": [success_rate_str],
            }
        return rows

    def _project_and_goal_entries(self, project2progress, goal2progress,
                                  fields, indirects):
        """Rows for projects and goals; goals also show their task's Indirect
        (from indirects, the Indirect of each of the cycle's tasks by pk)"""
        entries = {}
        # TODO also display plans in this list
        for project, progress in project2progress.items():
            entries[project] = {
                "_pk": [project],
                "A Class": ["Project"],
                # TODO full pk not necessary here - remove params and span
                "Description": [f"@{{{project}}}"],
                "Progress": [str(progress.progress)],
                "Total": [str(progress.total)],
                "Z %": [
                    f"{(str(progress.percentage()) + '%').ljust(5)} {progress.bar()}"
                ],
            }
        for goal_pk, progress in goal2progress.items():
            entries[goal_pk] = {
                "_pk": [goal_pk],
                "A Class": ["Goal"],
                "A Domain": _domains(fields.get(goal_pk, {})),
                # TODO full pk not necessary here - remove params and span
                "Description": [f"@{{tasks {goal_pk}}}"],
                INDIRECT_COLUMN: [indirects.get(goal_pk, "")],
                "Progress": [str(progress.progress)],
                "Total": [str(progress.total)],
                "Z %": [
                    f"{(str(progress.percentage()) + '%').ljust(5)} {progress.bar()}"
                ],
            }
        return entries

    def _workstream_entries(self, progress, workstreams):
        entries = {}
        for workstream, amount in workstreams.items():
            entries[workstream] = {
                "_pk": [f"@{{{workstream}}}"],
                "A Class": ["Workstream"],
                "Description": [progress.describe(workstream)],
                "Progress": [str(amount.progress)],
                "Total": [str(amount.total)],
                "Z %": [
                    f"{(str(amount.percentage()) + '%').ljust(5)} {amount.bar()}"
                ],
            }
        return entries


def _domains(attrs):
    """The (bare) nouns of an entry's .Domain attributes"""
    return [
        client_utils.parse_foreign(domain)[1]
        if domain and client_utils.is_foreign(domain) else domain
        for domain in attrs.get("Domain", []) if domain
    ]


ProgressAmount = goals.ProgressAmount
