package register

import "fmt"

// Only the method, a known stage and the response status may cross the
// process boundary. The fixture URL contains a private per-run nonce.
type access struct {
	Method string `json:"method"`
	Status int    `json:"status"`
	Stage  string `json:"stage,omitempty"`
}

const accessLimit = 40

func (a access) line(plan []step) string {
	if a.Method == "GET" && a.Status == 200 && a.Stage == "" {
		return "GET  /fixture  200"
	}
	if a.Method != "POST" {
		return ""
	}
	if (a.Status == 400 || a.Status == 422) && a.Stage == "" {
		return fmt.Sprintf("POST /fixture  %d · 页面提交无效", a.Status)
	}
	if a.Status == 200 {
		for _, step := range plan[len(startupSteps) : len(plan)-1] {
			if step.name == a.Stage {
				return "POST /fixture  200 · " + step.name + " · " + step.label
			}
		}
	}
	return ""
}
