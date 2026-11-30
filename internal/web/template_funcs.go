package web

import (
	"html/template"
)

func simpleTemplateFuncs() template.FuncMap {
	return template.FuncMap{"minutes": func() []string { return []string{"0", "1", "10", "60", "1440"} }, "delay": delayLabel, "recent": recentList, "rulesURL": rulesURL, "connectURL": connectURL, "emoji": func(name string) string {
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
