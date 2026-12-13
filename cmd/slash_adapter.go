package cmd

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/CmfH009/microgravity/internal/engine"
	"github.com/CmfH009/microgravity/internal/git"
	"github.com/CmfH009/microgravity/internal/history"
	"github.com/CmfH009/microgravity/internal/models"
	"github.com/CmfH009/microgravity/internal/ollama"
	"github.com/CmfH009/microgravity/internal/router"
	"github.com/CmfH009/microgravity/internal/scheduler"
	"github.com/CmfH009/microgravity/internal/slash"
)

type engineSlashSession struct {
	mu         sync.RWMutex
	sess       *engine.Session
	notifyChan chan string
	catalog    []models.ModelInfo
}

var _ slash.Session = (*engineSlashSession)(nil)

func adaptEngineSessionForSlash(sess *engine.Session, notifyChan chan string) slash.Session {
	if sess == nil {
		return nil
	}
	return &engineSlashSession{
		sess:       sess,
		notifyChan: notifyChan,
	}
}

func (a *engineSlashSession) Snapshot() slash.SessionInfo {
	if a == nil || a.sess == nil {
		return slash.SessionInfo{}
	}
	msgs := a.sess.GetMessages()
	routingMode := string(a.sess.GetRoutingMode())
	chars := 0
	for _, m := range msgs {
		chars += len(m.Content)
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slash.SessionInfo{
		SessionName:      a.sess.Config.SessionName,
		Cwd:              a.sess.Config.Cwd,
		ActiveModel:      a.sess.Config.ActiveModel,
		CloudModelName:   a.sess.Config.CloudModel,
		LocalModelName:   a.sess.Config.LocalModel,
		LocalFastModel:   a.sess.Config.LocalFastModel,
		LocalHeavyModel:  a.sess.Config.LocalHeavyModel,
		OpenAIBaseURL:    a.sess.Config.OpenAIBaseURL,
		RoutingMode:      routingMode,
		ConversationText: a.sess.Conversation.String(),
		MessageChars:     chars,
		MessageCount:     len(msgs),
		MCPCount:         len(a.sess.Config.MCPClients),
		LoadedSkills:     a.sess.Config.LoadedSkills,
	}
}

func (a *engineSlashSession) ClearHistory() {
	if a == nil || a.sess == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sess.ClearHistory()
}

func (a *engineSlashSession) SetRoutingMode(mode string) {
	if a == nil || a.sess == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sess.SetRoutingMode(mode)
}

func (a *engineSlashSession) SetModel(modelID, provider string) {
	if a == nil || a.sess == nil {
		return
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	a.mu.Lock()
	var dm router.DiscoveredModel
	var found bool
	if m, ok := models.GetModelByID(a.catalog, modelID); ok && m.Discovered != nil {
		dm = *m.Discovered
		found = true
	}
	ollamaBase := a.sess.Config.OllamaBaseURL
	openAIBase := a.sess.Config.OpenAIBaseURL
	if prov == "cloud" || (prov == "" && router.IsCloudModel(modelID)) {
		a.sess.Config.ExplicitProvider = "cloud"
		a.sess.Config.ActiveModel = modelID
		a.sess.Config.CloudModel = modelID
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	if !found {
		eps := router.DefaultDiscoveryEndpoints(ollamaBase)
		if resolved, ok := router.ResolveDiscoveredModel(modelID, prov, eps); ok {
			dm = resolved
		} else if prov == router.ProviderOpenAI {
			dm = router.DiscoveredModel{ID: modelID, Name: modelID, Provider: router.ProviderOpenAI, Backend: "openai", BaseURL: openAIBase}
		} else {
			dm = router.DiscoveredModel{ID: modelID, Name: modelID, Provider: router.ProviderOllama, Backend: "ollama", BaseURL: ollamaBase}
		}
	}
	a.sess.SwitchLocalModel(dm)
}

func (a *engineSlashSession) SetMode(mode string) {
	if a == nil || a.sess == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sess.Config.Mode = mode
}

func (a *engineSlashSession) SetCavemanLevel(level string) {
	if a == nil || a.sess == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sess.Config.CavemanLevel = level
}

func (a *engineSlashSession) SwitchSession(name string) error {
	if a == nil || a.sess == nil {
		return fmt.Errorf("no active session")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	history.CurrentSession = name
	a.sess.Config.SessionName = name
	return a.sess.LoadSavedHistory()
}

func (a *engineSlashSession) Rewind() (*git.Checkpoint, error) {
	if a == nil || a.sess == nil {
		return nil, fmt.Errorf("no active engine session to rewind")
	}
	return a.sess.Rewind()
}

func (a *engineSlashSession) RestoreCheckpoint(commitSHA string) error {
	if a == nil || a.sess == nil || a.sess.CheckpointMgr == nil {
		return fmt.Errorf("checkpoint manager not initialized")
	}
	return a.sess.CheckpointMgr.RestoreCheckpoint(commitSHA)
}

func (a *engineSlashSession) LatestCheckpoint() (*git.Checkpoint, bool) {
	if a == nil || a.sess == nil || a.sess.CheckpointMgr == nil {
		return nil, false
	}
	return a.sess.CheckpointMgr.Latest()
}

func (a *engineSlashSession) ScheduleTimer(dur time.Duration, msg string) (int, error) {
	if a == nil || a.sess == nil || a.sess.Config.Scheduler == nil {
		return 0, fmt.Errorf("scheduler is not initialized on this session")
	}
	notify := a.notifyChan
	if notify == nil {
		notify = a.sess.Config.NotifyChan
	}
	id := a.sess.Config.Scheduler.ScheduleTimer(dur, msg, scheduler.ConditionNever, "", notify)
	return id, nil
}

func newSlashHandler(sess *engine.Session, notifyChan chan string, supportsOverlays bool) *slash.Handler {
	adapted := adaptEngineSessionForSlash(sess, notifyChan)
	slashSess, _ := adapted.(*engineSlashSession)
	return slash.NewHandler(adapted, slash.Options{
		DefaultLocalModel: modelName,
		SupportsOverlays:  supportsOverlays,
		ScanModels: func(ctx context.Context) ([]slash.ModelOption, error) {
			catalog, err := models.NewScanner().Scan(ctx)
			if err != nil {
				return nil, err
			}
			if slashSess != nil {
				slashSess.mu.Lock()
				slashSess.catalog = catalog
				slashSess.mu.Unlock()
			}
			opts := make([]slash.ModelOption, 0, len(catalog))
			for _, m := range catalog {
				opts = append(opts, slash.ModelOption{
					ID:       m.ID,
					Name:     m.Name,
					Provider: m.Provider,
					Badge:    m.RenderBadge(),
				})
			}
			return opts, nil
		},
		EnsureLocalModel: func(ctx context.Context, modelID string) bool {
			if slashSess != nil {
				slashSess.mu.RLock()
				m, ok := models.GetModelByID(slashSess.catalog, modelID)
				slashSess.mu.RUnlock()
				if ok && m.Discovered != nil && m.Discovered.Provider == router.ProviderOpenAI {
					return false
				}
			}
			url := baseURL
			if sess != nil && sess.Config.OllamaBaseURL != "" {
				url = sess.Config.OllamaBaseURL
			}
			if url == "" {
				url = "http://localhost:11434"
			}
			ollama.EnsureOllamaAt(url, true)
			client := ollama.NewClient(url)
			hasModel, _ := client.HasModel(ctx, modelID)
			if !hasModel {
				go func(mn string) {
					_ = client.Pull(context.Background(), mn, nil)
				}(modelID)
				return true
			}
			return false
		},
	})
}
