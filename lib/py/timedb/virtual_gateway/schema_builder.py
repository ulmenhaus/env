"""vt.schema_builder lists the resources that make up schematized prompts and
attributes, broken down by type:

* profile: a profile schema, i.e. a noun with .Class = @{nouns Schema} and
  .Class (Secondary) = @{nouns Profile} (typically with .Dimension attributes)
* dimension: a unidimensional schema, i.e. any other noun with
  .Class = @{nouns Schema} (typically with a .ValueSet)
* template: a noun with .Class = @{nouns Template} (see vt.templates)

Rows are always grouped by "Resource Type" since each type has its own
attributes. Each row shows the noun's attributes (for dimensions just their
secondary class, Function, and ValueSet; for profiles their secondary class,
Dimension, Function, and Schema.Action/Direct/Parent attachment rules; for
templates everything other than .Class, always including their Schema,
Template.Action/Direct rules, and Text) along with the derived columns
"Resource Type", Item, and (other than for templates, which nothing
references) "Used By" which lists the resources that reference it. The
derived columns take precedence over any attribute of the same name (and are named so as not to collide with existing
attributes, e.g. some schemas have a .Type of their own).

The table is read-only except for:

* the "Class (Secondary)" column, writing to which overwrites the value of
  the entry's .Class (Secondary) assertion (e.g. to mark a schema as a
  profile with @{nouns Profile})
* the "ValueSet" column of dimensions, writing to which overwrites the value
  of the entry's .ValueSet assertion (e.g. @{ratings 5} or @{nouns X}). A
  bulleted list sets multiple value sets and an empty value removes it.
* the "Schema" column of templates, which is an enum of the profiles.
  Writing to it overwrites the template's .Schema and an empty value
  removes it.
* the "Template.Action" and "Template.Direct" columns of templates (the
  rules for which tasks the template is for, see
  client_utils.find_matching_auxiliaries) and their "Text". Writing one
  overwrites its value. A bulleted list sets multiple rules (but not for
  Text, which is always written as is) and an empty value removes it.
* the "Dimension" column of profiles, which is an enum of the dimensions
  (those not yet in any profile first). Writing a single value toggles that
  dimension on or off, writing a bulleted list (even of one) sets the
  dimensions to exactly those listed, and writing an empty value removes
  them all.
* "Resource Type" (which jql provides for the selected breakdown when
  creating an entry), which is written as the corresponding secondary class:
  @{nouns Generic Unidimensional} for a dimension and @{nouns Profile} for a
  profile (it's ignored for templates)
* creating a dimension or profile: writing to the pk of an entry that doesn't
  exist yet (as jql does for a new entry, along with the selected breakdown's
  Resource Type) creates the noun "[schemas] <pk>" under schemas with
  .Class = @{nouns Schema} and the type's secondary class. Templates can't
  be created yet.
* duplicating a row, which creates a copy of its noun (with " copy" or
  " copy N" appended to its description so that its pk is unique) along
  with copies of all of its assertions
* deleting a row, which deletes all assertions on its entry and then the
  entry itself
"""

import ast
import collections

from timedb import client_utils, pks, schema
from timedb.virtual_gateway import common

from jql import jql_pb2, jql_pb2_grpc

TABLE_NAME = "vt.schema_builder"

TYPE_COLUMN = "Resource Type"
ITEM_COLUMN = "Item"
USED_BY_COLUMN = "Used By"

TYPE_DIMENSION = "dimension"
TYPE_PROFILE = "profile"
TYPE_TEMPLATE = "template"

SCHEMA_CLASS = "Schema"
TEMPLATE_CLASS = "Template"
PROFILE_SECONDARY_CLASS = "@{nouns Profile}"

# The attribute columns shown for each type of resource. Types not listed
# show all of their attributes (other than .Class).
SHOWN_ATTRIBUTES = {
    TYPE_DIMENSION: ["Class (Secondary)", "Function", "ValueSet"],
    TYPE_PROFILE: [
        "Class (Secondary)",
        "Dimension",
        "Function",
        "Schema.Action",
        "Schema.Direct",
        "Schema.Parent",
    ],
}

SECONDARY_CLASS_FIELD = "Class (Secondary)"
DIMENSION_FIELD = "Dimension"
VALUE_SET_FIELD = "ValueSet"
SCHEMA_FIELD = "Schema"
TEMPLATE_ACTION_FIELD = "Template.Action"
TEMPLATE_DIRECT_FIELD = "Template.Direct"
TEXT_FIELD = "Text"

# Attribute columns that may be written. Writing one overwrites the value of
# the entry's assertion (or, for those in LIST_FIELDS, sets multiple given a
# bulleted list) except for Dimension, writing a single value to which
# toggles that dimension (see _write_dimensions).
WRITABLE_FIELDS = {
    SECONDARY_CLASS_FIELD,
    DIMENSION_FIELD,
    VALUE_SET_FIELD,
    SCHEMA_FIELD,
    TEMPLATE_ACTION_FIELD,
    TEMPLATE_DIRECT_FIELD,
    TEXT_FIELD,
}

# Writable attribute columns for which a bulleted list sets multiple values.
# Text isn't one of them since a template's text may itself be a list.
LIST_FIELDS = {
    SECONDARY_CLASS_FIELD,
    VALUE_SET_FIELD,
    SCHEMA_FIELD,
    TEMPLATE_ACTION_FIELD,
    TEMPLATE_DIRECT_FIELD,
}

# Attribute columns that are always shown for types that otherwise show all of
# their attributes, so that they can be set on items that don't have them yet
ALWAYS_SHOWN_ATTRIBUTES = {
    TYPE_TEMPLATE: [
        SCHEMA_FIELD, TEMPLATE_ACTION_FIELD, TEMPLATE_DIRECT_FIELD, TEXT_FIELD
    ],
}

# The derived columns not shown for each type of resource
HIDDEN_DERIVED_COLUMNS = {TYPE_TEMPLATE: {USED_BY_COLUMN}}

# New resources are created as schema nouns under this parent and context
SCHEMAS_PARENT = "schemas"
SCHEMAS_CONTEXT = "schemas"

# The types of resources that can be created from the table
CREATABLE_TYPES = (TYPE_DIMENSION, TYPE_PROFILE)

# The secondary class that writing a Resource Type sets on an entry. None
# means the Resource Type is accepted but ignored.
RESOURCE_TYPE_SECONDARY_CLASSES = {
    TYPE_DIMENSION: "@{nouns Generic Unidimensional}",
    TYPE_PROFILE: PROFILE_SECONDARY_CLASS,
    TYPE_TEMPLATE: None,
}


class SchemaBuilderBackend(jql_pb2_grpc.JQLServicer):

    def __init__(self, client):
        super().__init__()
        self.client = client

    def ListRows(self, request, context):
        rows = self._query_rows()
        return common.list_rows(
            TABLE_NAME,
            rows,
            _with_type_grouping(request),
            values={
                DIMENSION_FIELD: _dimension_values(rows),
                SCHEMA_FIELD: _items_of_type(rows, TYPE_PROFILE),
            },
        )

    def GetRow(self, request, context):
        rows = self._query_rows()
        full_pk = _full_pk(request.pk)
        if full_pk not in rows:
            raise ValueError("Unknown row", request.pk)
        return common.return_row(TABLE_NAME, rows[full_pk])

    def WriteRow(self, request, context):
        source = _duplication_source(request)
        if source:
            _duplicate_resource(self.client, source)
            return jql_pb2.WriteRowResponse()
        fields = _translate_resource_type(request.fields)
        unwritable = set(fields) - WRITABLE_FIELDS
        if unwritable:
            raise NotImplementedError(
                f"{TABLE_NAME} does not support writing {sorted(unwritable)}"
            )
        full_pk = _full_pk(request.pk)
        if not _entry_exists(self.client, full_pk):
            # jql creates new entries by writing to a pk that doesn't exist
            # yet along with the selected breakdown's Resource Type
            full_pk = _create_resource(self.client, request.pk,
                                       request.fields.get(TYPE_COLUMN, ""))
        if not fields:
            return jql_pb2.WriteRowResponse()
        _, assn_pks = client_utils.get_fields_for_items(
            self.client, "", [full_pk], fields=list(fields))
        for field, value in fields.items():
            existing = assn_pks[full_pk].get(field, [])
            if field == DIMENSION_FIELD:
                _write_dimensions(self.client, full_pk, value, existing)
            elif field in LIST_FIELDS and value.startswith("* "):
                _replace_attribute(self.client, full_pk, field,
                                   _from_bulleted_list(value), existing)
            else:
                _overwrite_attribute(self.client, full_pk, field, value,
                                     existing)
        return jql_pb2.WriteRowResponse()

    def DeleteRow(self, request, context):
        """Deletes the resource: all assertions on its entry and then the
        entry itself. Assertions on other entries that reference it (e.g.
        a profile's .Dimension) are left in place."""
        full_pk = _full_pk(request.pk)
        table, pk = client_utils.parse_full_pk(full_pk)
        _, assn_pks = client_utils.get_fields_for_items(
            self.client, "", [full_pk])
        for assns in assn_pks[full_pk].values():
            for assn_pk, _ in assns:
                self.client.DeleteRow(
                    jql_pb2.DeleteRowRequest(
                        table=schema.Tables.Assertions,
                        pk=assn_pk,
                    ))
        self.client.DeleteRow(jql_pb2.DeleteRowRequest(table=table, pk=pk))
        return jql_pb2.DeleteRowResponse()

    def IncrementEntry(self, request, context):
        raise NotImplementedError(f"{TABLE_NAME} is read-only")

    def _query_rows(self):
        schemas = client_utils.nouns_with_class(self.client, SCHEMA_CLASS)
        templates = client_utils.nouns_with_class(self.client, TEMPLATE_CLASS)
        fields, _ = client_utils.get_fields_for_items(self.client, "",
                                                      schemas + templates)
        types = {}
        for full_pk in schemas:
            is_profile = PROFILE_SECONDARY_CLASS in fields[full_pk].get(
                'Class (Secondary)', [])
            types[full_pk] = TYPE_PROFILE if is_profile else TYPE_DIMENSION
        for full_pk in templates:
            types[full_pk] = TYPE_TEMPLATE
        used_by = _used_by(types, fields)
        rows = {}
        for full_pk, resource_type in types.items():
            shown = SHOWN_ATTRIBUTES.get(resource_type)
            if shown is None:
                row = {
                    field: values
                    for field, values in fields[full_pk].items()
                    if field != 'Class'
                }
                for field in ALWAYS_SHOWN_ATTRIBUTES.get(resource_type, []):
                    row.setdefault(field, [])
            else:
                # Always include the shown attributes, even when the item
                # doesn't have them, so that their columns are consistent
                row = {field: fields[full_pk].get(field, []) for field in shown}
            # The derived columns are set last so that they take precedence
            # over any attribute of the same name
            row.update({
                "_pk": [full_pk],
                TYPE_COLUMN: [resource_type],
                ITEM_COLUMN: [_foreign(full_pk)],
                USED_BY_COLUMN: used_by.get(full_pk, []),
            })
            for column in HIDDEN_DERIVED_COLUMNS.get(resource_type, ()):
                del row[column]
            rows[full_pk] = row
        return rows


def _full_pk(pk):
    """Returns the full pk ("nouns <pk>") of the entry for a row's pk. Listed
    rows already use full pks, but a pk the user enters for a new entry is
    just the noun's pk since every resource in this table is a noun."""
    prefix = f"{schema.Tables.Nouns} "
    return pk if pk.startswith(prefix) else f"{prefix}{pk}"


def _duplication_source(request):
    """Returns the full pk of the resource being duplicated if the request
    is for duplicating one. jql duplicates a row by writing all of its
    values (including its Item) to its pk with a suffix that doesn't exist
    yet."""
    if request.update_only or ITEM_COLUMN not in request.fields:
        return ""
    item = request.fields[ITEM_COLUMN]
    if not item or not client_utils.is_foreign(item):
        return ""
    source = client_utils.full_pk(*client_utils.parse_foreign(item))
    new = _full_pk(request.pk)
    if new == source or not new.startswith(source):
        return ""
    return source


def _duplicate_resource(client, source):
    """Creates a copy of the resource's noun (with a description suffixed so
    that its pk is unique) along with copies of all of its assertions and
    returns the copy's full pk"""
    table, pk = client_utils.parse_full_pk(source)
    resp = client.GetRow(jql_pb2.GetRowRequest(table=table, pk=pk))
    noun = {
        col.name: entry.formatted
        for col, entry in zip(resp.columns, resp.row.entries)
    }
    # The copy is its own item so it doesn't share the source's feed or
    # position in the source's project
    for field in (schema.Fields.Coordinal, schema.Fields.Feed):
        if field in noun:
            noun[field] = ""
    description = noun[schema.Fields.Description]
    if not description:
        raise ValueError("Cannot duplicate an anonymous noun", pk)
    for attempt in range(1, 1000):
        suffix = " copy" if attempt == 1 else f" copy {attempt}"
        noun[schema.Fields.Description] = description + suffix
        new_pk = pks.pk_for_noun(noun)
        new_full_pk = client_utils.full_pk(table, new_pk)
        if not _entry_exists(client, new_full_pk):
            break
    else:
        raise ValueError("Could not find a unique pk for the copy of", pk)
    client.WriteRow(
        jql_pb2.WriteRowRequest(
            table=table,
            pk=new_pk,
            fields={
                field: value
                for field, value in noun.items()
                if field != schema.Fields.Identifier
            },
            insert_only=True,
        ))
    assns = client.ListRows(
        jql_pb2.ListRowsRequest(
            table=schema.Tables.Assertions,
            conditions=[
                jql_pb2.Condition(requires=[
                    jql_pb2.Filter(
                        column=schema.Fields.Arg0,
                        equal_match=jql_pb2.EqualMatch(value=source),
                    ),
                ]),
            ],
        ))
    _, cmap = client_utils.list_rows_meta(assns)
    for row in assns.rows:
        fields = {
            field: row.entries[cmap[field]].formatted
            for field in (schema.Fields.Relation, schema.Fields.Arg1,
                          schema.Fields.Order)
        }
        fields[schema.Fields.Arg0] = new_full_pk
        client.WriteRow(
            jql_pb2.WriteRowRequest(
                table=schema.Tables.Assertions,
                pk=pks.pk_for_assertion(fields),
                fields=fields,
                insert_only=True,
            ))
    return new_full_pk


def _translate_resource_type(fields):
    """Returns the fields to write with any Resource Type (e.g. as provided by
    jql for the selected breakdown when creating an entry) translated into
    the secondary class it corresponds to. An explicitly provided secondary
    class takes precedence."""
    fields = dict(fields)
    if TYPE_COLUMN not in fields:
        return fields
    resource_type = fields.pop(TYPE_COLUMN)
    if resource_type not in RESOURCE_TYPE_SECONDARY_CLASSES:
        raise ValueError("Unknown resource type", resource_type)
    secondary_class = RESOURCE_TYPE_SECONDARY_CLASSES[resource_type]
    if secondary_class is not None:
        fields.setdefault(SECONDARY_CLASS_FIELD, secondary_class)
    return fields


def _create_resource(client, name, resource_type):
    """Creates a new schema noun for a resource of the given type and returns
    its full pk. The noun is created under schemas (so its pk is
    "[schemas] <name>") with .Class = @{nouns Schema}. The caller is
    responsible for setting its secondary class."""
    if resource_type not in CREATABLE_TYPES:
        raise NotImplementedError(
            f"{TABLE_NAME} does not yet support creating resources of type "
            f"{resource_type!r}")
    for prefix in (f"{schema.Tables.Nouns} ", f"[{SCHEMAS_CONTEXT}] "):
        if name.startswith(prefix):
            name = name[len(prefix):]
    noun = {
        schema.Fields.Identifier: "",
        schema.Fields.Modifier: "",
        schema.Fields.Context: SCHEMAS_CONTEXT,
        schema.Fields.Coordinal: "",
        schema.Fields.Description: name,
        schema.Fields.Disambiguator: "",
        schema.Fields.Parent: SCHEMAS_PARENT,
        schema.Fields.NounRelation: "",
        schema.Fields.Status: schema.Values.StatusSatisfied,
    }
    pk = pks.pk_for_noun(noun)
    full_pk = client_utils.full_pk(schema.Tables.Nouns, pk)
    if _entry_exists(client, full_pk):
        raise ValueError("Resource already exists", pk)
    client.WriteRow(
        jql_pb2.WriteRowRequest(
            table=schema.Tables.Nouns,
            pk=pk,
            fields={
                field: noun[field]
                for field in (schema.Fields.Context,
                              schema.Fields.Description,
                              schema.Fields.Parent, schema.Fields.Status)
            },
            insert_only=True,
        ))
    _overwrite_attribute(client, full_pk, "Class",
                         client_utils.foreign_pk(schema.Tables.Nouns,
                                                 SCHEMA_CLASS), [])
    return full_pk


def _entry_exists(client, full_pk):
    table, pk = client_utils.parse_full_pk(full_pk)
    resp = client.ListRows(
        jql_pb2.ListRowsRequest(
            table=table,
            conditions=[
                jql_pb2.Condition(requires=[
                    jql_pb2.Filter(
                        column=schema.primary_for_table(table),
                        equal_match=jql_pb2.EqualMatch(value=pk),
                    ),
                ]),
            ],
            limit=1,
        ))
    return len(resp.rows) > 0


def _items_of_type(rows, resource_type):
    """Returns the items (as references) of the given type of resource"""
    return sorted(row[ITEM_COLUMN][0] for row in rows.values()
                  if row[TYPE_COLUMN] == [resource_type])


def _dimension_values(rows):
    """Returns the values to select from for a profile's Dimension: the
    dimensions (as references) with those not yet a dimension of any
    profile listed first since they're the most likely to be added."""
    dimensions = _items_of_type(rows, TYPE_DIMENSION)
    in_profiles = {
        ref
        for row in rows.values() if row[TYPE_COLUMN] == [TYPE_PROFILE]
        for ref in row.get(DIMENSION_FIELD, [])
    }
    return sorted(dimensions, key=lambda ref: ref in in_profiles)


def _write_dimensions(client, full_pk, value, existing):
    """Writes the item's dimensions. A bulleted list (even of one) sets the
    dimensions to exactly those listed, an empty value removes them all,
    and any other value toggles that single dimension, which is what the
    jql client sends when a value is selected from the enum."""
    if not value or value.startswith("* "):
        _replace_attribute(client, full_pk, DIMENSION_FIELD,
                           _from_bulleted_list(value), existing)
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
    orders = [_order_of(assn_pk) for assn_pk, _ in existing]
    if None in orders:
        # We can't tell which orders are taken, so renumber them all
        _replace_attribute(client, full_pk, DIMENSION_FIELD,
                           [current for _, current in existing] + [value],
                           existing)
        return
    _insert_attribute(client, full_pk, DIMENSION_FIELD, value,
                      max(orders, default=-1) + 1)


def _from_bulleted_list(value):
    return value[2:].split("\n* ") if value else []


def _order_of(assn_pk):
    """Returns the order of an assertion from its pk, or None if the pk
    isn't in the format that includes it"""
    try:
        _relation, _arg0, order = ast.literal_eval(assn_pk)
        return int(order)
    except (ValueError, SyntaxError, TypeError):
        return None


def _replace_attribute(client, full_pk, field, values, existing):
    """Replaces all of the item's assertions for the attribute with ones for
    the given values, in order"""
    for assn_pk, _ in existing:
        client.DeleteRow(
            jql_pb2.DeleteRowRequest(
                table=schema.Tables.Assertions,
                pk=assn_pk,
            ))
    for order, value in enumerate(values):
        _insert_attribute(client, full_pk, field, value, order)


def _insert_attribute(client, full_pk, field, value, order):
    fields = {
        schema.Fields.Relation: f".{field}",
        schema.Fields.Arg0: full_pk,
        schema.Fields.Arg1: value,
        schema.Fields.Order: str(order),
    }
    client.WriteRow(
        jql_pb2.WriteRowRequest(
            table=schema.Tables.Assertions,
            pk=pks.pk_for_assertion(fields),
            fields=fields,
            insert_only=True,
        ))


def _overwrite_attribute(client, full_pk, field, value, existing):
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
            _insert_attribute(client, full_pk, field, value, 0)
    for assn_pk in to_delete:
        client.DeleteRow(
            jql_pb2.DeleteRowRequest(
                table=schema.Tables.Assertions,
                pk=assn_pk,
            ))


def _used_by(types, fields):
    """Returns a map from each resource's full pk to references to the
    resources that use it: the profiles that have it as a dimension or the
    templates that have it as a schema"""
    used_by = collections.defaultdict(list)
    for full_pk, resource_type in types.items():
        if resource_type == TYPE_PROFILE:
            referenced = fields[full_pk].get('Dimension', [])
        elif resource_type == TYPE_TEMPLATE:
            referenced = fields[full_pk].get('Schema', [])
        else:
            continue
        for ref in referenced:
            # Dimensions may be plain strings rather than references to
            # schema nouns, in which case there's no resource to link
            if ref and client_utils.is_foreign(ref):
                used_by[client_utils.strip_foreign(ref)].append(
                    _foreign(full_pk))
    return used_by


def _foreign(full_pk):
    table, pk = client_utils.parse_full_pk(full_pk)
    return client_utils.foreign_pk(table, pk)


def _with_type_grouping(request):
    """Returns a copy of the request whose first grouping is by type, since
    this table only supports listing resources broken down by type. Unless
    another type is selected, dimensions are shown first since they're the
    building blocks of the other types."""
    grouped = jql_pb2.ListRowsRequest()
    grouped.CopyFrom(request)
    groupings = list(grouped.group_by.groupings)
    for grouping in groupings:
        if grouping.field == TYPE_COLUMN:
            if not grouping.selected:
                grouping.selected = TYPE_DIMENSION
            return grouped
    del grouped.group_by.groupings[:]
    grouped.group_by.groupings.extend([
        jql_pb2.RequestedGrouping(field=TYPE_COLUMN, selected=TYPE_DIMENSION)
    ] + groupings)
    return grouped
