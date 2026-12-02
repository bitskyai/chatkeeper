package web

import (
	"errors"
	"html/template"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func simpleTemplateFuncs() template.FuncMap {
	return template.FuncMap{"page": func(key string) string { return navPages[key] }, "redact": pluginapi.Redact, "minutes": func() []string { return []string{"0", "1", "10", "60", "1440"} }, "delay": delayLabel, "recent": recentList, "from": cardsFrom, "rulesURL": rulesURL, "connectURL": connectURL, "dict": dict, "emoji": func(name string) string {
		if name == "file_cabinet" {
			return "🗄️"
		}
		return ":" + name + ":"
	}}
}

// delayLabel names an undo window in words: 1 minute, 10 minutes, 1 hour, 1 day.
func delayLabel(minutes string) string {
	switch minutes {
	case "1":
		return "1 minute"
	case "60":
		return "1 hour"
	case "1440":
		return "1 day"
	}
	return minutes + " minutes"
}

// dict builds the argument of a partial that takes several named values:
// {{template "emoji-picker" (dict "Name" "trigger" "Value" .Trigger)}}.
func dict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, errors.New("dict needs a name before each value")
	}
	out := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		name, ok := pairs[i].(string)
		if !ok {
			return nil, errors.New("dict names are strings")
		}
		out[name] = pairs[i+1]
	}
	return out, nil
}

// navPages are the navigation labels, keyed by the page's path, taken from
// the names the rest of ChatKeeper uses when it points a person at a page.
var navPages = map[string]string{"home": pluginapi.PageHome, "workflow": pluginapi.PageWorkflow, "threads": pluginapi.PageSaved, "activity": pluginapi.PageActivity, "settings": pluginapi.PageSettings}
