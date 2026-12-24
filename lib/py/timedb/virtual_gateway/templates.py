"""vt.templates lets the user fill out a template noun.

A template is a noun with the assertion .Class = @{nouns Template}. It has a
.Schema attribute referencing a profile (see vt.profiles) whose .Dimension
attributes each reference a schema with a value-set, and a .Text attribute
which is a python format string. The table has one column per dimension
which the user populates (as enums of the schema's values) and a final Text
column which is the template's text interpolated with those values.

Within the text a dimension is referenced by the pk of its schema noun,
e.g. a dimension of @{nouns Mood} is referenced as {Mood}. The name between
the braces is taken literally (so pks like "[schemas] Topic" work) and {{ / }}
produce literal braces. Dimensions that haven't been populated yet are left
as-is in the rendered text.

A query may also give the task the template is being filled out for with a
filter on the "-> Task" column (e.g. -> Task = tasks <pk>, as the runner
does when opening a template for a task). Every dimension whose schema has a
.ValueSet of tasks (e.g. @{tasks *}) is then populated with a reference to
that task, overriding any value populated for it.
"""

import collections
import re

from timedb import client_utils, schema
from timedb.virtual_gateway import common, schema_values

from jql import jql_pb2, jql_pb2_grpc

TEMPLATE_CLASS = "Template"
TABLE_NAME = "vt.templates"
TARGET_COLUMN = "-> Item"
TASK_COLUMN = "-> Task"
TEXT_COLUMN = "Text"


class TemplatesBackend(jql_pb2_grpc.JQLServicer):

    def __init__(self, client):
        super().__init__()
        self.client = client
        # The populated values for each template, keyed by the template's
        # full pk and then by dimension. This state is kept only in memory
        # for the lifetime of the gateway.
        self.state = collections.defaultdict(dict)

    def ListRows(self, request, context):
        targets = client_utils.selected_targets(request, column=TARGET_COLUMN)
        if not targets:
            return common.possible_targets(
                self.client,
                request,
                TABLE_NAME,
                candidates=client_utils.nouns_with_class(
                    self.client, TEMPLATE_CLASS),
            )
        task, request = _take_task_context(request)
        rows, schema2values = self._query_templates(targets, task)
        return common.list_rows(TABLE_NAME,
                                rows,
                                request,
                                values=schema2values,
                                client=self.client)

    def _query_templates(self, targets, task=None):
        template_fields, _ = client_utils.get_fields_for_items(
            self.client, "", targets, fields=['Schema', 'Text'])
        template_to_profile = {
            template: client_utils.strip_foreign(fields['Schema'][0])
            for template, fields in template_fields.items()
            if fields['Schema'] and client_utils.is_foreign(fields['Schema'][0])
        }
        profile_to_dimensions = schema_values.get_dimensions(
            self.client, list(set(template_to_profile.values())))
        all_dimensions = set().union(*profile_to_dimensions.values())
        schema2values = schema_values.get_values_for_schemas(
            self.client, all_dimensions)
        # TODO the task is the only context so far but this could be
        # generalized to any entry the template is filled out for (e.g.
        # populating a dimension whose value set is @{nouns X} with the
        # task's direct or indirect object if it's a child or member of X)
        context_values = {}
        if task:
            task_ref = client_utils.foreign_pk(
                *client_utils.parse_full_pk(task))
            context_values = {
                dimension: task_ref
                for dimension in _task_dimensions(self.client, all_dimensions)
            }
        rows = {}
        for template, fields in template_fields.items():
            dimensions = profile_to_dimensions.get(
                template_to_profile.get(template), [])
            # The context overrides any values populated by the user
            populated = {**self.state[template], **context_values}
            row = {
                "_pk": [template],
                TARGET_COLUMN: [template],
                TEXT_COLUMN: [
                    render("\n".join(fields['Text']), dimensions, populated)
                ],
            }
            for dimension in dimensions:
                value = populated.get(dimension, "")
                row[dimension] = [value] if value else []
            rows[template] = row
        return rows, schema2values

    def GetRow(self, request, context):
        rows, _ = self._query_templates([request.pk])
        return common.return_row(TABLE_NAME, rows[request.pk])

    def WriteRow(self, request, context):
        populated = self.state[request.pk]
        for field, value in request.fields.items():
            if field in (TARGET_COLUMN, TEXT_COLUMN, "_pk"):
                continue
            populated[field] = value
        return jql_pb2.WriteRowResponse()


def _take_task_context(request):
    """Returns the task (a full pk, e.g. "tasks <pk>") the query gives as the
    context for filling out templates, if any, along with a copy of the
    request without that filter (since rows don't have a Task column to
    filter on)"""
    task = None
    stripped = jql_pb2.ListRowsRequest()
    stripped.CopyFrom(request)
    for condition in stripped.conditions:
        kept = []
        for f in condition.requires:
            if f.column == TASK_COLUMN and f.WhichOneof(
                    'match') == 'equal_match':
                task = f.equal_match.value
            else:
                kept.append(f)
        del condition.requires[:]
        condition.requires.extend(kept)
    return task, stripped


def _task_dimensions(client, dimensions):
    """Returns the dimensions whose schemas have a value set of tasks"""
    schema_full_pks = [
        client_utils.strip_foreign(ref) for ref in dimensions
        if ref and client_utils.is_foreign(ref)
    ]
    schema_fields, _ = client_utils.get_fields_for_items(client,
                                                         "",
                                                         schema_full_pks,
                                                         fields=['ValueSet'])
    return [
        client_utils.foreign_pk(*client_utils.parse_full_pk(full_pk))
        for full_pk, fields in schema_fields.items()
        if any(
            client_utils.is_foreign(value_set) and client_utils.parse_foreign(
                value_set)[0] == schema.Tables.Tasks
            for value_set in fields['ValueSet'])
    ]


def _interpolation_key(dimension):
    if client_utils.is_foreign(dimension) and dimension:
        table, pk = client_utils.parse_foreign(dimension)
        if table == schema.Tables.Nouns:
            return pk
    return dimension


# Matches an escaped brace ({{ or }}) or a {placeholder}. The placeholder is
# taken literally (unlike str.format) since dimension names are noun pks that
# commonly contain characters like [, ., : and ! which str.format would
# interpret as indexing, attribute access, format specs, or conversions.
_PLACEHOLDER = re.compile(r"\{\{|\}\}|\{([^{}]+)\}")


def render(text, dimensions, populated):
    """Interpolates text with the populated values of each dimension.
    Placeholders for dimensions that aren't populated are left as-is."""
    values = {}
    for dimension in dimensions:
        value = populated.get(dimension, "")
        if value:
            values[_interpolation_key(dimension)] = client_utils.present_attrs(
                [value])

    def substitute(match):
        token = match.group(0)
        if token == "{{":
            return "{"
        if token == "}}":
            return "}"
        return values.get(match.group(1), token)

    return _PLACEHOLDER.sub(substitute, text)
