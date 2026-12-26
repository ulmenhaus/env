"""vt.form displays the progress of filling out a form as a matrix.

A form is the set of form rows contained in an entry (for now only tasks are
supported). The entry contains each form row with a .FormRow assertion
referencing a virtual entity, e.g. @{vt.form_row <random-id>}, and each form
row in turn has the assertions

* .Section: the row of the matrix the question belongs to
* .SubSection: the column of the matrix the question belongs to
* .Page: groups questions within a cell (used when editing a cell)
* .Question: the question to be answered
* .Answer: the answer, optionally starting with an indicator (a rating,
  checkbox, or traffic light, see markdown_form). The question is yet to be
  answered if the answer has no text other than its indicator.

Like other virtual tables vt.form first lists the entries to choose from
(those containing at least one form row) to be selected by filtering on the
"-> Item" column. Once selected, there is one row per section and one column
per sub-section, both in order of first appearance when walking the entry's
.FormRow assertions by their Order. Each cell displays how many of its
questions are answered, colored red if none are, yellow if some are, and
green if all are (including cells with no questions at all).

The value of each cell (as opposed to its display value) is a markdown
encoding of its questions and answers: a "# <page>" heading for each page
and, below it, a "## <question>" heading for each of the page's questions
followed by the question's answer, e.g.

    # Events

    ## What did I ship or finish this week?

    Wrapped the schema builder virtual table.

    ## What's left over?

Writing a cell parses its markdown and updates every answer that differs
from the current one. Questions left out of the written markdown are left
as they are. The write fails, without updating anything, if the markdown
doesn't follow this structure or names a page or question that the cell
doesn't have.

See markdown_form for the details of the encoding.
"""

import json

import markdown_form

from timedb import client_utils, schema
from timedb.virtual_gateway import common

from jql import jql_pb2, jql_pb2_grpc

TABLE_NAME = "vt.form"
FORM_ROW_TABLE = "vt.form_row"
FORM_ROW_RELATION = "FormRow"
TARGET_COLUMN = "-> Item"
SECTION_COLUMN = "Section"
ORDER_COLUMN = "_Order"
MISSING = "(none)"

_RED = "\033[31m"
_YELLOW = "\033[33m"
_GREEN = "\033[32m"
_RESET = "\033[0m"


class FormBackend(jql_pb2_grpc.JQLServicer):

    def __init__(self, client):
        super().__init__()
        self.client = client

    def ListRows(self, request, context):
        targets = client_utils.selected_targets(request, column=TARGET_COLUMN)
        if not targets:
            return common.possible_targets(self.client,
                                           request,
                                           TABLE_NAME,
                                           candidates=self._entries_with_forms())
        matrix, sub_sections = self._query_matrix(targets)
        response = common.list_rows(
            TABLE_NAME,
            _matrix_to_rows(matrix, sub_sections),
            request,
            field_order=[SECTION_COLUMN] + sub_sections,
            default_order_by=ORDER_COLUMN,
        )
        _display_progress(response, matrix, sub_sections)
        return response

    def GetRow(self, request, context):
        target, _ = json.loads(request.pk)
        matrix, sub_sections = self._query_matrix([target])
        rows = _matrix_to_rows(matrix, sub_sections)
        if request.pk not in rows:
            raise ValueError("no such pk", request.pk)
        return common.return_row(TABLE_NAME, rows[request.pk])

    def WriteRow(self, request, context):
        if not request.update_only:
            raise NotImplementedError(
                f"{TABLE_NAME} does not support creating or duplicating rows")
        target, section = json.loads(request.pk)
        matrix, _ = self._query_matrix([target])
        cells = matrix.get((target, section))
        if cells is None:
            raise ValueError("no such pk", request.pk)
        # Validate every field before writing anything so that a write
        # either fully applies or doesn't apply at all
        updates = []
        for field, value in request.fields.items():
            if field in ("_pk", ORDER_COLUMN, TARGET_COLUMN, SECTION_COLUMN):
                continue
            if field not in cells:
                raise ValueError(f"{section} has no sub-section {field!r}")
            updates.extend(_answer_updates(cells[field], value))
        for question, answer in updates:
            self._write_answer(question, answer)
        return jql_pb2.WriteRowResponse()

    def _write_answer(self, question, answer):
        if question.answer_assn:
            self.client.WriteRow(
                jql_pb2.WriteRowRequest(
                    table=schema.Tables.Assertions,
                    pk=question.answer_assn,
                    fields={schema.Fields.Arg1: answer},
                    update_only=True,
                ))
            return
        arg0 = client_utils.full_pk(FORM_ROW_TABLE, question.form_row)
        self.client.WriteRow(
            jql_pb2.WriteRowRequest(
                table=schema.Tables.Assertions,
                pk=str((".Answer", arg0, "0000")),
                fields={
                    schema.Fields.Relation: ".Answer",
                    schema.Fields.Arg0: arg0,
                    schema.Fields.Arg1: answer,
                },
                insert_only=True,
            ))

    def _entries_with_forms(self):
        response = self.client.ListRows(
            jql_pb2.ListRowsRequest(
                table=schema.Tables.Assertions,
                conditions=[
                    jql_pb2.Condition(requires=[
                        jql_pb2.Filter(
                            column=schema.Fields.Relation,
                            equal_match=jql_pb2.EqualMatch(
                                value=f".{FORM_ROW_RELATION}"),
                        ),
                    ]),
                ],
            ))
        _, cmap = client_utils.list_rows_meta(response)
        # Deduplicate while preserving order
        return list(
            dict.fromkeys(row.entries[cmap[schema.Fields.Arg0]].formatted
                          for row in response.rows
                          if row.entries[cmap[schema.Fields.Arg0]].formatted.
                          startswith(f"{schema.Tables.Tasks} ")))

    def _query_matrix(self, targets):
        """Returns the questions of the targets' forms (the targets being
        full pks of the entries containing the forms) as a dict of (target,
        section) to sub-section to the cell's Questions. Both levels are in
        order of first appearance, and so are the sub-sections returned
        alongside. Every section has every sub-section, though cells may
        have no questions."""
        target_fields, _ = client_utils.get_fields_for_items(
            self.client, "", targets, fields=[FORM_ROW_RELATION])
        # Form rows of each target in the order the target contains them
        target_form_rows = {
            target: [
                client_utils.parse_full_pk(client_utils.strip_foreign(ref))[1]
                for ref in fields[FORM_ROW_RELATION]
                if client_utils.is_foreign(ref) and client_utils.parse_foreign(
                    ref)[0] == FORM_ROW_TABLE
            ]
            for target, fields in target_fields.items()
        }
        all_form_rows = [
            form_row for form_rows in target_form_rows.values()
            for form_row in form_rows
        ]
        form_row_fields, form_row_assns = {}, {}
        if all_form_rows:
            form_row_fields, form_row_assns = client_utils.get_fields_for_items_by_pk(
                self.client,
                FORM_ROW_TABLE,
                all_form_rows,
                fields=["Section", "SubSection", "Page", "Question", "Answer"])

        sub_sections = []
        matrix = {}
        for target in targets:
            for form_row in target_form_rows.get(target, []):
                fields = form_row_fields.get(form_row, {})
                sub_section = _first(fields.get("SubSection"))
                if sub_section not in sub_sections:
                    sub_sections.append(sub_section)
                answer_assns = form_row_assns.get(form_row, {}).get("Answer", [])
                matrix.setdefault((target, _first(fields.get("Section"))),
                                  {}).setdefault(sub_section, []).append(
                                      Question(
                                          form_row=form_row,
                                          page=_first(fields.get("Page")),
                                          question=_first(fields.get("Question")),
                                          answer="\n".join(fields.get("Answer", [])),
                                          answer_assn=answer_assns[0][0]
                                          if len(answer_assns) == 1 else None,
                                      ))
        for cells in matrix.values():
            for sub_section in sub_sections:
                cells.setdefault(sub_section, [])
        return matrix, sub_sections


class Question(object):

    def __init__(self, form_row, page, question, answer, answer_assn):
        self.form_row = form_row
        self.page = page
        self.question = question
        self.answer = answer
        # The pk of the question's .Answer assertion, if it has exactly one
        self.answer_assn = answer_assn

    @property
    def answered(self):
        return markdown_form.is_answered(self.answer)


def _matrix_to_rows(matrix, sub_sections):
    rows = {}
    for order, ((target, section), cells) in enumerate(matrix.items()):
        pk = json.dumps([target, section])
        row = {
            "_pk": [pk],
            ORDER_COLUMN: [str(order)],
            TARGET_COLUMN: [target],
            SECTION_COLUMN: [section],
        }
        for sub_section in sub_sections:
            markdown = encode_cell(cells[sub_section])
            row[sub_section] = [markdown] if markdown else []
        rows[pk] = row
    return rows


def _display_progress(response, matrix, sub_sections):
    """Replaces the display values of the response's sub-section cells (the
    markdown of their questions) with how far along they are"""
    primary = client_utils.get_primary(response)
    cmap = {column.name: i for i, column in enumerate(response.columns)}
    for row in response.rows:
        cells = matrix[tuple(json.loads(row.entries[primary].formatted))]
        for sub_section in sub_sections:
            if sub_section not in cmap:
                continue
            questions = cells[sub_section]
            answered = sum(question.answered for question in questions)
            row.entries[cmap[sub_section]].display_value = colorize_progress(
                answered, len(questions))
    for sub_section in sub_sections:
        if sub_section in cmap:
            column = response.columns[cmap[sub_section]]
            column.max_length = max(len(sub_section), len("00/00"))


def encode_cell(questions):
    """Encodes the questions of a cell as a markdown form with a page for
    each of their pages (in order of first appearance)"""
    pages = {}
    for question in questions:
        pages.setdefault(question.page, markdown_form.Page(
            question.page)).questions.append(
                markdown_form.Question(question.question, question.answer))
    return markdown_form.render(pages.values())


def decode_cell(markdown):
    """Parses the markdown form of a cell into a list of (page, question,
    answer). Raises a ValueError if the markdown isn't a form."""
    return [(page.title, question.title, question.answer)
            for page in markdown_form.parse(markdown)
            for question in page.questions]


def _answer_updates(questions, markdown):
    """Returns (Question, new answer) for each question whose answer in
    markdown (the written value of the cell with the given questions)
    differs from its current one. Raises a ValueError if the markdown
    can't be parsed or refers to a question the cell doesn't have."""
    by_heading = {}
    for question in questions:
        by_heading.setdefault((question.page, question.question),
                              []).append(question)
    seen = {}
    updates = []
    for page, title, answer in decode_cell(markdown):
        candidates = by_heading.get((page, title))
        if not candidates:
            raise ValueError(f"no question {title!r} on page {page!r}")
        # Questions that repeat on a page are matched in order
        occurrence = seen.get((page, title), 0)
        if occurrence >= len(candidates):
            raise ValueError(
                f"question {title!r} appears on page {page!r} more times "
                "than it exists")
        seen[(page, title)] = occurrence + 1
        question = candidates[occurrence]
        if answer != markdown_form.normalize_answer(question.answer):
            if question.answer_assn is None and question.answer:
                raise ValueError(
                    f"question {title!r} has more than one answer")
            updates.append((question, answer))
    return updates


def _first(values):
    values = [value for value in (values or []) if value]
    return values[0] if values else MISSING


def colorize_progress(answered, total):
    """Displays progress through a cell's questions, colored red if nothing
    is answered, yellow if partially, and green if complete"""
    if answered >= total:
        color = _GREEN
    elif answered == 0:
        color = _RED
    else:
        color = _YELLOW
    return f"{color}{answered}/{total}{_RESET}"
