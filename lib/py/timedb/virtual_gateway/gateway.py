from timedb.virtual_gateway import active_reminders, attributes, form, goal_builder, habituals, ideas, kits, practices, profiles, project_initiatives, relatives, reminders, review, schema_builder, templates, tools

from jql import jql_pb2_grpc


class Gateway(jql_pb2_grpc.JQLServicer):

    def __init__(self, client):
        super().__init__()
        self.backends = {
            "vt.active_reminders": active_reminders.ActiveRemindersBackend(client),
            "vt.attributes": attributes.AttributesBackend(client),
            "vt.form": form.FormBackend(client),
            "vt.goal_builder": goal_builder.GoalBuilderBackend(client),
            "vt.habituals": habituals.HabitualsBackend(client),
            "vt.ideas": ideas.IdeasBackend(client),
            "vt.kits": kits.KitsBackend(client),
            "vt.practices": practices.PracticesBackend(client),
            "vt.profiles": profiles.ProfilesBackend(client),
            "vt.project_initiative_nouns": project_initiatives.NounsBackend(client),
            "vt.project_initiative_assertions": project_initiatives.AssertionsBackend(client),
            "vt.relatives": relatives.RelativesBackend(client),
            "vt.reminders": reminders.RemindersBackend(client),
            "vt.review": review.ReviewBackend(client),
            "vt.schema_builder": schema_builder.SchemaBuilderBackend(client),
            "vt.templates": templates.TemplatesBackend(client),
            "vt.tools": tools.ToolsBackend(client),
        }

    def _handle_request(self, request, context, method):
        for table, backend in self.backends.items():
            if not table.startswith(request.table):
                continue
            return getattr(backend, method)(request, context)
        raise ValueError("Unknown table", request.table)

    def ListRows(self, request, context):
        return self._handle_request(request, context, "ListRows")

    def IncrementEntry(self, request, context):
        return self._handle_request(request, context, "IncrementEntry")

    def WriteRow(self, request, context):
        return self._handle_request(request, context, "WriteRow")

    def DeleteRow(self, request, context):
        return self._handle_request(request, context, "DeleteRow")

    def GetRow(self, request, context):
        return self._handle_request(request, context, "GetRow")

