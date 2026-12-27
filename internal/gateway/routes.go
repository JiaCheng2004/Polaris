package gateway

import (
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/analytics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/conversation"
	"github.com/JiaCheng2004/Polaris/internal/gateway/discovery"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/evaluation"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/media"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/operations"
	"github.com/JiaCheng2004/Polaris/internal/gateway/projects"
	"github.com/JiaCheng2004/Polaris/internal/gateway/realtime"
	"github.com/JiaCheng2004/Polaris/internal/gateway/uploads"
	"github.com/JiaCheng2004/Polaris/internal/gateway/video"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/gin-gonic/gin"
)

// newEngine returns an engine that also answers unknown routes as the API answers.
func newEngine() *gin.Engine {
	engine := gin.New()
	engine.HandleMethodNotAllowed = true
	engine.NoRoute(httputil.Handle(func(*gin.Context) error {
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "route_not_found", "", "There is no such route.")
	}))
	engine.NoMethod(httputil.Handle(func(*gin.Context) error {
		return apierror.NewError(http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "", "This route does not support the method of the request.")
	}))
	return engine
}

// registerRoutes lays down the public API. The order of the middleware matters:
//   - What reports on requests comes before what can refuse them, and before Recovery,
//     which turns a panic into an answer.
//   - WriteTimeout comes before everything that writes an answer.
//   - BodyLimit needs the deadline of ExecutionScope.
func registerRoutes(engine *gin.Engine, deps Dependencies) {
	engine.Use(
		middleware.RequestID(),
		middleware.Runtime(deps.Runtime),
		middleware.WriteTimeout(deps.Runtime),
		middleware.Tracing(),
		middleware.Logger(deps.Logger),
		middleware.Metrics(deps.Metrics),
		middleware.Recovery(deps.Logger),
		middleware.CORS(deps.Runtime),
		middleware.Shed(deps.Reliability),
		middleware.ExecutionScope(deps.Reliability),
		middleware.BodyLimit(deps.Runtime),
	)
	health := newOperations(deps)
	if deps.Config.Deployment.Profile == config.DeploymentProduction {
		// The rest is on the private listener.
		engine.GET("/health", httputil.Handle(health.Live))
	} else {
		registerOperations(engine, deps, health)
	}

	v1 := engine.Group("/v1",
		middleware.Auth(deps.Runtime, deps.Persistence.evaluation, deps.AuthCache, deps.VirtualKeyCache, deps.Logger, deps.Durable.Authenticator),
		middleware.RateLimit(deps.Runtime, deps.Cache, deps.Logger, deps.Metrics),
		middleware.Budget(deps.Runtime, deps.Persistence.evaluation, deps.Metrics, deps.AuditLogger, deps.Logger, deps.Durable.Budgets),
		middleware.Usage(deps.RequestLogger, deps.Logger),
	)
	registerModels(engine, v1, deps)
	registerFiles(v1, deps)
	registerControlPlane(v1, deps)
	if deps.Persistence.evaluation != nil {
		registerMCP(engine, deps)
	}
}

func registerOperations(engine *gin.Engine, deps Dependencies, health *operations.Handler) {
	engine.GET("/health", httputil.Handle(health.Live))
	engine.GET("/ready", httputil.Handle(health.Ready))
	engine.GET(deps.Config.Observability.Metrics.Path, httputil.Handle(health.Metrics))
}

// allow returns the handlers of a route that needs a permission.
func allow(action identity.Action, handler httputil.Handler) []gin.HandlerFunc {
	return []gin.HandlerFunc{middleware.RequireAction(action), httputil.Handle(handler)}
}

// registerModels lays down everything that models do.
func registerModels(engine *gin.Engine, v1 *gin.RouterGroup, deps Dependencies) {
	common := endpoint.Deps{Runtime: deps.Runtime, Metrics: deps.Metrics}

	models := discovery.New(deps.Runtime)
	v1.GET("/models", allow(identity.ActionProjectRead, models.Models)...)
	v1.GET("/model-capabilities", allow(identity.ActionProjectRead, models.Capabilities)...)

	chats := conversation.New(conversation.Deps{Deps: common, Cache: deps.Cache, Files: deps.Persistence.production, Reliability: deps.Reliability})
	v1.POST("/interactions", allow(identity.ActionInteract, chats.Interactions)...)
	v1.POST("/chat/completions", allow(identity.ActionInteract, chats.Chat)...)
	v1.POST("/responses", allow(identity.ActionInteract, chats.Responses)...)
	v1.POST("/messages", allow(identity.ActionInteract, chats.Messages)...)
	v1.POST("/tokens/count", allow(identity.ActionInteract, chats.CountTokens)...)
	v1.POST("/admin/cache/purge", middleware.ControlPlaneEnabled(deps.Runtime), middleware.ControlPlaneAdmin(deps.Runtime), httputil.Handle(chats.PurgeSemanticCache))

	works := media.New(media.Deps{Deps: common, Cache: deps.Cache})
	v1.POST("/embeddings", allow(identity.ActionEmbed, works.Embed)...)
	v1.POST("/images/generations", allow(identity.ActionMediaCreate, works.GenerateImages)...)
	v1.POST("/images/edits", allow(identity.ActionMediaCreate, works.EditImage)...)
	v1.POST("/audio/speech", allow(identity.ActionMediaCreate, works.Speak)...)
	v1.POST("/audio/transcriptions", allow(identity.ActionMediaCreate, works.Transcribe)...)

	videos := video.New(video.Deps{Deps: common, Jobs: deps.Durable.Jobs})
	v1.POST("/videos", middleware.RequireAction(identity.ActionMediaCreate), once(deps, "/v1/videos"), httputil.Handle(videos.Create))
	v1.GET("/videos/:id", allow(identity.ActionMediaCreate, videos.Get)...)
	v1.GET("/videos/:id/content", allow(identity.ActionMediaCreate, videos.Content)...)
	v1.DELETE("/videos/:id", allow(identity.ActionMediaCreate, videos.Cancel)...)

	sessions := realtime.New(realtime.Deps{Deps: common, Sessions: deps.Durable.Sessions, Budgets: deps.Durable.Budgets, Drainer: deps.StreamDrainer})
	v1.POST("/realtime/sessions", allow(identity.ActionRealtimeCreate, sessions.CreateAudio)...)
	v1.POST("/audio/transcriptions/stream", allow(identity.ActionRealtimeCreate, sessions.CreateTranscription)...)
	// The secret of its session is all that a socket needs.
	sockets := engine.Group("/v1", middleware.Usage(deps.RequestLogger, deps.Logger))
	sockets.GET("/realtime/sessions/:id/ws", httputil.Handle(sessions.ConnectAudio))
	sockets.GET("/audio/transcriptions/stream/:id/ws", httputil.Handle(sessions.ConnectTranscription))
}

// once lets a creation with the same idempotency key take effect only once.
func once(deps Dependencies, path string) gin.HandlerFunc {
	return middleware.Idempotency(deps.Runtime, deps.Persistence.evaluation, deps.Metrics, path, deps.Durable.Idempotency)
}

func registerFiles(v1 *gin.RouterGroup, deps Dependencies) {
	files := uploads.New(uploads.Deps{
		Runtime: deps.Runtime, Store: deps.Persistence.production, Evaluation: deps.Persistence.evaluation, Audit: deps.AuditLogger,
	})
	v1.POST("/files", allow(identity.ActionFileWrite, files.Upload)...)
	v1.GET("/files", allow(identity.ActionFileRead, files.List)...)
	v1.GET("/files/:id", allow(identity.ActionFileRead, files.Get)...)
	v1.GET("/files/:id/content", allow(identity.ActionFileRead, files.Content)...)
	v1.DELETE("/files/:id", allow(identity.ActionFileWrite, files.Delete)...)
}

// registerControlPlane lays down the control plane of projects or that of the evaluation
// modes. The reports are the same for both.
func registerControlPlane(v1 *gin.RouterGroup, deps Dependencies) {
	handle := httputil.Handle
	control := v1.Group("", middleware.ControlPlaneEnabled(deps.Runtime))
	admin := control.Group("", middleware.ControlPlaneAdmin(deps.Runtime))

	reports := analytics.New(deps.Persistence.production)
	v1.GET("/usage", allow(identity.ActionProjectRead, reports.KeyUsage)...)
	admin.GET("/admin/usage", handle(reports.Usage))
	admin.GET("/admin/audit-events", handle(reports.AuditEvents))

	project := projects.New(projects.Deps{Runtime: deps.Runtime, Directory: deps.Durable.Directory, Budgets: deps.Durable.Budgets})
	v1.GET("/auth/me", handle(project.Principal))
	if deps.Persistence.evaluation == nil {
		control.GET("/project", allow(identity.ActionProjectRead, project.Project)...)
		admin.POST("/service-accounts", once(deps, "/v1/service-accounts"), handle(project.CreateServiceAccount))
		admin.GET("/service-accounts", handle(project.ListServiceAccounts))
		admin.DELETE("/service-accounts/:id", handle(project.RevokeServiceAccount))
		admin.POST("/api-keys", once(deps, "/v1/api-keys"), handle(project.CreateAPIKey))
		admin.GET("/api-keys", handle(project.ListAPIKeys))
		admin.DELETE("/api-keys/:id", handle(project.RevokeAPIKey))
		admin.POST("/budgets", once(deps, "/v1/budgets"), handle(project.CreateBudget))
		admin.GET("/budgets", handle(project.ListBudgets))
		admin.PATCH("/budgets/:id", handle(project.UpdateBudget))
		admin.DELETE("/budgets/:id", handle(project.ArchiveBudget))
		return
	}

	tables := evaluation.New(evaluation.Deps{
		Runtime: deps.Runtime, Store: deps.Persistence.evaluation, Tools: deps.ToolRegistry,
		APIKeys: deps.AuthCache, VirtualKeys: deps.VirtualKeyCache, Audit: deps.AuditLogger,
	})
	v1.POST("/keys", handle(tables.CreateKey))
	v1.GET("/keys", handle(tables.ListKeys))
	v1.DELETE("/keys/:id", handle(tables.RevokeKey))
	admin.POST("/projects", handle(tables.CreateProject))
	admin.GET("/projects", handle(tables.ListProjects))
	admin.POST("/virtual_keys", handle(tables.CreateVirtualKey))
	admin.GET("/virtual_keys", handle(tables.ListVirtualKeys))
	admin.DELETE("/virtual_keys/:id", handle(tables.RevokeVirtualKey))
	admin.POST("/policies", handle(tables.CreatePolicy))
	admin.GET("/policies", handle(tables.ListPolicies))
	admin.POST("/budgets", handle(tables.CreateBudget))
	admin.GET("/budgets", handle(tables.ListBudgets))
	admin.POST("/tools", handle(tables.CreateTool))
	admin.GET("/tools", handle(tables.ListTools))
	admin.POST("/toolsets", handle(tables.CreateToolset))
	admin.GET("/toolsets", handle(tables.ListToolsets))
	admin.POST("/mcp/bindings", handle(tables.CreateMCPBinding))
	admin.GET("/mcp/bindings", handle(tables.ListMCPBindings))
}
