package phone

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// apiParam is one query parameter of an agent endpoint.
type apiParam struct {
	Name     string
	Desc     string
	Required bool
}

var (
	providerParam = apiParam{Name: "provider", Desc: "Linked provider module id, when more than one is linked"}
	cursorParam   = apiParam{Name: "cursor", Desc: "next_cursor from the previous page"}
	pathParamRE   = regexp.MustCompile(`\{([a-z_]+)\}`)
)

func str(desc string) map[string]any {
	out := map[string]any{"type": "string"}
	if desc != "" {
		out["description"] = desc
	}
	return out
}

func object(props map[string]any, required ...string) map[string]any {
	out := map[string]any{"type": "object", "properties": props}
	if len(required) > zero {
		out["required"] = required
	}
	return out
}

func enum(desc string, values ...string) map[string]any {
	out := str(desc)
	out["enum"] = values
	return out
}

var (
	settingsBody = object(map[string]any{
		"calls_page_access":    enum("Who sees the Calls page", accessStaff, accessAttorney),
		"auto_dismiss_default": map[string]any{"type": "boolean", "description": "Auto-dismiss later calls from a classified number by default"},
		"intent_window_hours":  map[string]any{"type": "integer", "minimum": one, "description": "Hours to pair a finished call with a click-to-call intent"},
	}, "calls_page_access", "auto_dismiss_default", "intent_window_hours")
	clickToCallBody = object(map[string]any{
		"to_e164":    str("Number to call, in E.164 form such as +15555550100"),
		"contact_id": str("Contact being called"),
		"matter_id":  str("Matter the call is for; when left out and the contact has more than one open matter, the reply asks for one"),
		"provider":   str("Linked provider module id, when more than one is linked"),
	}, "to_e164")
	classifyBody = object(map[string]any{
		"e164":         str("Number in E.164 form"),
		"class":        enum("Number class", numberClasses...),
		"auto_dismiss": map[string]any{"type": "boolean", "description": "Auto-dismiss later calls from this number; defaults to the auto_dismiss_default setting"},
	}, "e164", "class")
	callMatterBody = object(map[string]any{
		"matter_id":  str("Matter to link; defaults to the context token's matter"),
		"contact_id": str("Contact to link with the call"),
	})
	meetingAssignBody = object(map[string]any{
		"matter_id": str("Matter to link"),
	}, "matter_id")
	meetingLinkBody = object(map[string]any{
		"calendar_event_id":     str("Core calendar event id"),
		"topic":                 str("Meeting topic"),
		"start":                 map[string]any{"type": "string", "format": "date-time", "description": "Start time"},
		"duration_minutes":      map[string]any{"type": "integer", "description": "Length in minutes"},
		"host_provider_user_id": str("The provider user who hosts the meeting"),
		"provider":              str("Linked meetings provider module id, when more than one is linked"),
	}, "calendar_event_id")
	backfillBody = object(map[string]any{
		"from": map[string]any{"type": "string", "format": "date-time", "description": "Start of the time range"},
		"to":   map[string]any{"type": "string", "format": "date-time", "description": "End of the time range"},
	}, "from", "to")
	staffMappingBody = object(map[string]any{
		"user_id":          str("Core user id"),
		"provider":         str("Provider module id"),
		"provider_user_id": str("The provider's user id"),
		"email":            str("The provider user's email"),
		"display_name":     str("The provider user's name"),
	}, "user_id", "provider", "provider_user_id")
)

func matterBody(meeting bool) map[string]any {
	if meeting {
		return meetingAssignBody
	}
	return callMatterBody
}

// operation is one OpenAPI operation built from a route.
func (rt route) operation() map[string]any {
	params := []any{}
	for _, m := range pathParamRE.FindAllStringSubmatch(rt.Path, -one) {
		params = append(params, map[string]any{"name": m[one], "in": "path", "required": true, "schema": str("")})
	}
	for _, q := range rt.Query {
		p := map[string]any{"name": q.Name, "in": "query", "required": q.Required, "schema": str("")}
		if q.Desc != "" {
			p["description"] = q.Desc
		}
		params = append(params, p)
	}
	if rt.Idempotent {
		params = append(params, map[string]any{"name": "Idempotency-Key", "in": "header", "required": false, "schema": str(""),
			"description": "Optional; the core makes the change once for each key"})
	}
	status := rt.Status
	if status == zero {
		status = http.StatusOK
	}
	op := map[string]any{
		"operationId": rt.OperationID,
		kindSummary:   rt.Summary,
		"responses": map[string]any{
			strconv.Itoa(status): map[string]any{
				"description": "OK",
				"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}},
			},
			"default": map[string]any{"$ref": "#/components/responses/Error"},
		},
	}
	if len(params) > zero {
		op["parameters"] = params
	}
	if rt.Body != nil {
		op["requestBody"] = map[string]any{
			"required": !rt.BodyOptional,
			"content":  map[string]any{"application/json": map[string]any{"schema": rt.Body}},
		}
	}
	return op
}

// openapiDoc is the agent API description: every /api/ route except the index alias.
func (s *Server) openapiDoc() map[string]any {
	paths := map[string]any{}
	for _, rt := range s.routes() {
		if !strings.HasPrefix(rt.Path, "/api/") || strings.Contains(rt.Path, "{$}") {
			continue
		}
		pm, _ := paths[rt.Path].(map[string]any)
		if pm == nil {
			pm = map[string]any{}
			paths[rt.Path] = pm
		}
		pm[strings.ToLower(rt.Method)] = rt.operation()
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Phone and meetings module API",
			"version": Version,
			"description": "Agent API of the phone Togavsu module, served by the core under /m/phone/api/. " +
				"Every call carries the viewer's X-Togavsu-Context-Token from POST /api/v1/modules/phone/context-tokens, " +
				"and the module acts only as that viewer can. Lists page with cursor and next_cursor.",
		},
		"servers":  []any{map[string]any{"url": Prefix}},
		"security": []any{map[string]any{"contextToken": []any{}}},
		"paths":    paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"contextToken": map[string]any{"type": "apiKey", "in": "header", "name": ContextHeader},
			},
			"responses": map[string]any{
				"Error": map[string]any{
					"description": "Refused",
					"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}},
				},
			},
			"schemas": map[string]any{
				"Error": object(map[string]any{"code": str(""), "message": str("")}, "code", "message"),
			},
		},
	}
}

func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.openapiDoc())
}
