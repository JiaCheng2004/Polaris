package middleware

import (
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/gin-gonic/gin"
)

func TestRequireAction(t *testing.T) {
	const project, evaluation = string(config.AuthModeProject), string(config.AuthModeStatic)
	reader := []identity.Action{identity.ActionProjectRead, identity.ActionFileRead}
	for name, test := range map[string]struct {
		caller AuthContext
		status int
		code   string
	}{
		"permitted":           {AuthContext{Mode: project, ProjectID: "a", PrincipalID: "b", Actions: reader}, 204, ""},
		"an administrator":    {AuthContext{Mode: project, ProjectID: "a", PrincipalID: "b", IsAdmin: true}, 204, ""},
		"something else":      {AuthContext{Mode: project, ProjectID: "a", PrincipalID: "b", Actions: reader[:1]}, 403, "action_not_allowed"},
		"nothing":             {AuthContext{Mode: project, ProjectID: "a", PrincipalID: "b"}, 403, "action_not_allowed"},
		"nobody":              {AuthContext{Mode: project, ProjectID: "a", IsAdmin: true, Actions: reader}, 401, "principal_missing"},
		"without a project":   {AuthContext{Mode: project, PrincipalID: "b", IsAdmin: true, Actions: reader}, 401, "principal_missing"},
		"an evaluation's key": {AuthContext{Mode: evaluation}, 204, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ran := false
			engine := gin.New()
			engine.GET("/v1/models", func(c *gin.Context) { SetAuthContext(c, test.caller) }, RequireAction(identity.ActionFileRead), func(c *gin.Context) {
				ran = true
				c.Status(http.StatusNoContent)
			})
			assertErrorCode(t, serve(engine, authorized("/v1/models", "")), test.status, test.code)
			if ran != (test.code == "") {
				t.Errorf("the handler ran = %v", ran)
			}
		})
	}
}
