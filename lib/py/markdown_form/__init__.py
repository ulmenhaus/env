"""Parsing and rendering of markdown forms.

A markdown form is a list of pages, each with a list of questions and their
answers, encoded as a "# <page>" heading for each page and, below it, a
"## <question>" heading for each of the page's questions followed by the
question's answer, e.g.

    # Events

    ## What did I ship or finish this week?

    Wrapped the schema builder virtual table.

    ## What's left over?

    # Signals

    ...

A question with an empty answer is just its heading. Only "#" and "##"
headings are structural: deeper headings and lines inside fenced code blocks
are part of an answer.

An answer may start with indicators, separated from each other by spaces
and from the answer's text by a "|", e.g. "●●●○○ | Solid week" or
"🟢 20% ➡️ 30% (+10pp) | On track". An indicator is one of

* a rating from 0 to 5: five bullets, the first of which are full ("●")
  and the rest empty ("○"), e.g. ●●●○○
* a checkbox: ❌ (unchecked) or ✅ (checked)
* a traffic light: 🔴, 🟡 or 🟢
* a percentage change: from one percentage to another, e.g.
  20% ➡️ 30% (+10pp). The difference in percentage points is derived from
  the two percentages so it's optional when parsing and always rendered.

A question is answered once its answer has text: indicators alone don't
make it answered.
"""

import re


RATING = "rating"
CHECKBOX = "checkbox"
TRAFFIC_LIGHT = "traffic light"
PERCENTAGE = "percentage"

RATING_FULL = "●"
RATING_EMPTY = "○"
RATING_SIZE = 5
CHECKBOX_VALUES = ("❌", "✅")
TRAFFIC_LIGHT_VALUES = ("🔴", "🟡", "🟢")
ARROW = "➡️"

# Each indicator token is matched at the start of what remains of the text
# before the "|"
_TOKENS = [
    (CHECKBOX, re.compile("|".join(CHECKBOX_VALUES))),
    (TRAFFIC_LIGHT, re.compile("|".join(TRAFFIC_LIGHT_VALUES))),
    (RATING, re.compile("[%s%s]{%d}" % (RATING_FULL, RATING_EMPTY, RATING_SIZE))),
    (PERCENTAGE,
     re.compile(r"(\d{1,3})%[ \t]*(?:➡\ufe0f?|→|->)[ \t]*(\d{1,3})%"
                r"(?:[ \t]*\([+\-−±]?\d+pp\))?")),
]


class Indicator(object):
    """An indicator of a kind and a value. For ratings, checkboxes and
    traffic lights the value is an index into the kind's values (for
    ratings, the number of full bullets) and for percentage changes it's the
    (from, to) percentages."""

    def __init__(self, kind, value):
        self.kind = kind
        self.value = value

    @classmethod
    def parse(cls, token):
        """Returns the Indicator token encodes or None if it isn't one"""
        indicators = parse_indicators(token)
        return indicators[0] if indicators and len(indicators) == 1 else None

    def format(self):
        if self.kind == CHECKBOX:
            return CHECKBOX_VALUES[self.value]
        if self.kind == TRAFFIC_LIGHT:
            return TRAFFIC_LIGHT_VALUES[self.value]
        if self.kind == PERCENTAGE:
            start, end = self.value
            difference = f"{self.difference:+d}" if self.difference else "±0"
            return f"{start}% {ARROW} {end}% ({difference}pp)"
        return RATING_FULL * self.value + RATING_EMPTY * (RATING_SIZE -
                                                           self.value)

    @property
    def cyclable(self):
        return self.kind != PERCENTAGE

    @property
    def size(self):
        """The number of values of the indicator's kind"""
        return {
            CHECKBOX: len(CHECKBOX_VALUES),
            TRAFFIC_LIGHT: len(TRAFFIC_LIGHT_VALUES),
            RATING: RATING_SIZE + 1,
        }[self.kind]

    @property
    def difference(self):
        """For percentage changes, the change in percentage points"""
        start, end = self.value
        return end - start

    def cycled(self, delta):
        """Returns the indicator moved delta values along, wrapping around"""
        return Indicator(self.kind, (self.value + delta) % self.size)

    def adjusted(self, delta):
        """For percentage changes, returns the indicator with the percentage
        it changes to moved by delta percentage points (within 0 and 100)"""
        start, end = self.value
        return Indicator(self.kind, (start, min(max(end + delta, 0), 100)))

    def __eq__(self, other):
        return isinstance(other, Indicator) and (self.kind, self.value) == (
            other.kind, other.value)

    def __repr__(self):
        return f"Indicator({self.kind!r}, {self.value!r})"


def parse_indicators(text):
    """Parses text consisting only of whitespace separated indicators,
    returning None if it has anything else"""
    indicators = []
    position = 0
    text = text.strip()
    while position < len(text):
        for kind, pattern in _TOKENS:
            match = pattern.match(text, position)
            if match:
                break
        else:
            return None
        if kind == CHECKBOX:
            value = CHECKBOX_VALUES.index(match.group(0))
        elif kind == TRAFFIC_LIGHT:
            value = TRAFFIC_LIGHT_VALUES.index(match.group(0))
        elif kind == RATING:
            token = match.group(0)
            value = len(token) - len(token.lstrip(RATING_FULL))
            if token != RATING_FULL * value + RATING_EMPTY * (RATING_SIZE - value):
                return None
        else:
            value = (int(match.group(1)), int(match.group(2)))
            if max(value) > 100:
                return None
        indicators.append(Indicator(kind, value))
        position = match.end()
        stripped = text[position:].lstrip()
        if stripped and len(stripped) == len(text) - position:
            # Indicators must be separated by whitespace
            return None
        position = len(text) - len(stripped)
    return indicators or None


def split_answer(answer):
    """Splits an answer into its indicators (empty if it has none) and text"""
    first, _, others = answer.partition("\n")
    head, separator, rest = first.partition("|")
    indicators = parse_indicators(head) if separator else None
    if not indicators:
        return [], answer
    if rest[:1] in (" ", "\t"):
        rest = rest[1:]
    return indicators, rest + ("\n" + others if "\n" in answer else "")


def join_answer(indicators, text):
    """The inverse of split_answer"""
    if not indicators:
        return text
    head = " ".join(indicator.format() for indicator in indicators)
    return f"{head} | {text}" if text else f"{head} |"


def is_answered(answer):
    """Whether an answer has text, as opposed to only indicators"""
    return bool(split_answer(answer)[1].strip())


class Question(object):

    def __init__(self, title, answer=""):
        self.title = title
        self.answer = answer

    @property
    def answered(self):
        return is_answered(self.answer)

    @property
    def indicators(self):
        return split_answer(self.answer)[0]

    @property
    def text(self):
        return split_answer(self.answer)[1]

    def __eq__(self, other):
        return isinstance(other, Question) and (self.title, self.answer) == (
            other.title, other.answer)

    def __repr__(self):
        return f"Question({self.title!r}, {self.answer!r})"


class Page(object):

    def __init__(self, title, questions=None):
        self.title = title
        self.questions = questions if questions is not None else []

    def __eq__(self, other):
        return isinstance(other, Page) and (self.title, self.questions) == (
            other.title, other.questions)

    def __repr__(self):
        return f"Page({self.title!r}, {self.questions!r})"


class ParseError(ValueError):
    pass


_FENCE = re.compile(r"^\s*(```|~~~)")
_HEADING = re.compile(r"^(#{1,2})(?:\s+(.*?))?\s*$")


def parse(markdown):
    """Parses a markdown form into a list of Pages. Raises a ParseError if
    the markdown isn't structured as a form."""
    pages = []
    lines = None
    in_fence = False
    for number, line in enumerate(markdown.split("\n"), start=1):
        if _FENCE.match(line):
            in_fence = not in_fence
        heading = None if in_fence else _HEADING.match(line)
        if heading is None:
            if lines is not None:
                lines.append(line)
            elif line.strip():
                raise ParseError(
                    f"line {number}: text outside of a question: {line!r}")
            continue
        level, title = len(heading.group(1)), (heading.group(2) or "")
        if not title:
            raise ParseError(f"line {number}: heading without a title")
        _finish(pages, lines)
        lines = None
        if level == 1:
            pages.append(Page(title))
            continue
        if not pages:
            raise ParseError(
                f"line {number}: question {title!r} is not under a page")
        pages[-1].questions.append(Question(title))
        lines = []
    if in_fence:
        raise ParseError("unterminated fenced code block")
    _finish(pages, lines)
    return pages


def _finish(pages, lines):
    if lines is not None:
        pages[-1].questions[-1].answer = normalize_answer("\n".join(lines))


def normalize_answer(answer):
    """Strips the blank lines around an answer, which aren't part of it"""
    return answer.strip("\n")


def render(pages):
    """Renders pages as a markdown form"""
    blocks = []
    for page in pages:
        blocks.append(f"# {page.title}")
        for question in page.questions:
            blocks.append(f"## {question.title}")
            answer = normalize_answer(question.answer)
            if answer.strip():
                blocks.append(answer)
    return "\n\n".join(blocks)
