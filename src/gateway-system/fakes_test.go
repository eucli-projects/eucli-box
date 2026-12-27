package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/installsource"
	"eucli-box/pkg/types"
	"eucli-box/pkg/workspaceprompt"
)

func newTestGateway(t *testing.T, fakes *gatewayFakes) System {
	t.Helper()
	var sources map[string]InstallSourceSystem
	if fakes.installSource != nil {
		sources = map[string]InstallSourceSystem{types.ReleaseArtifactKindTool: fakes.installSource}
	}
	if fakes.installSourcePlugin != nil {
		if sources == nil {
			sources = map[string]InstallSourceSystem{}
		}
		sources[types.ReleaseArtifactKindPlugin] = fakes.installSourcePlugin
	}
	return newTestGatewayWithConfig(t, fakes, Config{Addr: "127.0.0.1:0", InstallSources: sources, SessionChanges: fakes.sessionChanges})
}

// newTestGatewayWithConfig 用给定配置装配网关：
// 需要特殊配置（例如固定 Key、安装来源）的用例走这里，其余用例仍用 newTestGateway 拿默认配置。
func newTestGatewayWithConfig(t *testing.T, fakes *gatewayFakes, config Config) System {
	t.Helper()
	system, err := NewSystem(config, fakes.runtime, fakes.roles, fakes.workspaces, fakes.providers, fakes.tools, fakes.sessions, fakes.stickers, fakes.hooks, fakes.placeholders, fakes.systemPlugins, fakes.assist, fakes.releaseSource, fakes.requestRecords, fakes.promptLibraries, fakes.promptFolders, fakes.taskTrees)
	if err != nil {
		t.Fatalf("NewSystem() error = %v", err)
	}
	return system
}

type gatewayFakes struct {
	runtime             *fakeGatewayRuntime
	roles               *fakeGatewayRoles
	workspaces          *fakeGatewayWorkspaces
	providers           *fakeGatewayProviders
	tools               *fakeGatewayTools
	sessions            *fakeGatewaySessions
	stickers            *fakeGatewayStickers
	hooks               *fakeGatewayHooks
	placeholders        *fakeGatewayPlaceholders
	systemPlugins       *fakeGatewaySystemPlugins
	assist              *fakeGatewayAssist
	releaseSource       *fakeGatewayReleaseSource
	requestRecords      *fakeGatewayRequestRecords
	installSource       *fakeGatewayInstallSource
	installSourcePlugin *fakeGatewayInstallSource
	sessionChanges      *fakeGatewaySessionChanges

	promptLibraries *fakeGatewayPromptLibraries
	promptFolders   *fakeGatewayPromptFolders
	taskTrees       *fakeGatewayTaskTrees
}

func newGatewayFakes() *gatewayFakes {
	stickers := newFakeGatewayStickers()
	return &gatewayFakes{runtime: newFakeGatewayRuntime(), roles: newFakeGatewayRoles(), workspaces: newFakeGatewayWorkspaces(), providers: newFakeGatewayProviders(), tools: newFakeGatewayTools(), sessions: newFakeGatewaySessions(), stickers: stickers, hooks: &fakeGatewayHooks{}, placeholders: &fakeGatewayPlaceholders{}, systemPlugins: &fakeGatewaySystemPlugins{}, assist: &fakeGatewayAssist{stickers: stickers}, releaseSource: &fakeGatewayReleaseSource{}, requestRecords: newFakeGatewayRequestRecords(), promptLibraries: newFakeGatewayPromptLibraries(), promptFolders: newFakeGatewayPromptFolders(), taskTrees: newFakeGatewayTaskTrees(), installSource: newFakeGatewayInstallSource(), installSourcePlugin: newFakeGatewayInstallSource(), sessionChanges: newFakeGatewaySessionChanges()}
}

type fakeGatewayInstallSource struct {
	source  string
	problem string
	sources []installsource.Source
	setErr  error
	addErr  error
	updErr  error
	delErr  error
	sets    []string
}

func newFakeGatewayInstallSource() *fakeGatewayInstallSource {
	return &fakeGatewayInstallSource{source: installsource.OfficialSource, sources: []installsource.Source{}}
}

func (f *fakeGatewayInstallSource) CurrentSource() string {
	if f.problem != "" {
		return ""
	}
	return f.source
}

func (f *fakeGatewayInstallSource) Problem() string {
	return f.problem
}

func (f *fakeGatewayInstallSource) Sources() []installsource.Source {
	return append([]installsource.Source{}, f.sources...)
}

func (f *fakeGatewayInstallSource) Shelves() []installsource.Shelf {
	shelves := []installsource.Shelf{}
	for _, item := range f.sources {
		if item.Kind == installsource.SourceKindShelf {
			shelves = append(shelves, installsource.Shelf{Name: item.Name, Path: item.Path})
		}
	}
	return shelves
}

func (f *fakeGatewayInstallSource) SetSource(_ context.Context, source string) (string, error) {
	if f.setErr != nil {
		return f.source, f.setErr
	}
	if f.problem != "" {
		if source != installsource.OfficialSource {
			return f.source, errors.New("安装来源配置不可用")
		}
		f.sources = []installsource.Source{}
		f.problem = ""
	}
	f.sets = append(f.sets, source)
	f.source = source
	return source, nil
}

func (f *fakeGatewayInstallSource) AddSource(_ context.Context, source installsource.Source) ([]installsource.Source, error) {
	if f.addErr != nil {
		return f.Sources(), f.addErr
	}
	if source.Kind == installsource.SourceKindRemote && !strings.HasPrefix(source.IndexURL, "https://") {
		return f.Sources(), errors.New("网络来源的清单地址必须是 HTTPS")
	}
	if f.problem != "" {
		f.sources = []installsource.Source{}
		f.problem = ""
	}
	f.sources = append(f.sources, source)
	return f.Sources(), nil
}

func (f *fakeGatewayInstallSource) AddShelf(ctx context.Context, name string, path string) ([]installsource.Shelf, error) {
	_, err := f.AddSource(ctx, installsource.Source{Name: name, Kind: installsource.SourceKindShelf, Path: path})
	return f.Shelves(), err
}

func (f *fakeGatewayInstallSource) UpdateSource(_ context.Context, name string, patch installsource.SourcePatch) ([]installsource.Source, error) {
	if f.updErr != nil {
		return f.Sources(), f.updErr
	}
	if f.problem != "" {
		return f.Sources(), errors.New("安装来源配置不可用")
	}
	for index := range f.sources {
		item := &f.sources[index]
		if item.Name != name {
			continue
		}
		if patch.NewName != nil {
			if f.source == name {
				f.source = *patch.NewName
			}
			item.Name = *patch.NewName
		}
		if patch.NewKind != nil {
			item.Kind = *patch.NewKind
		}
		if patch.NewPath != nil {
			item.Path = *patch.NewPath
		}
		if patch.NewIndexURL != nil {
			item.IndexURL = *patch.NewIndexURL
		}
		return f.Sources(), nil
	}
	return f.Sources(), errors.New("来源不存在")
}

func (f *fakeGatewayInstallSource) UpdateShelf(ctx context.Context, name string, newName *string, newPath *string) ([]installsource.Shelf, error) {
	_, err := f.UpdateSource(ctx, name, installsource.SourcePatch{NewName: newName, NewPath: newPath})
	return f.Shelves(), err
}

func (f *fakeGatewayInstallSource) RemoveSource(_ context.Context, name string) ([]installsource.Source, error) {
	if f.delErr != nil {
		return f.Sources(), f.delErr
	}
	if f.problem != "" {
		return f.Sources(), errors.New("安装来源配置不可用")
	}
	kept := make([]installsource.Source, 0, len(f.sources))
	found := false
	for _, item := range f.sources {
		if item.Name == name {
			found = true
			continue
		}
		kept = append(kept, item)
	}
	if !found {
		return f.Sources(), errors.New("来源不存在")
	}
	f.sources = kept
	if f.source == name {
		f.source = installsource.OfficialSource
	}
	return f.Sources(), nil
}

func (f *fakeGatewayInstallSource) RemoveShelf(ctx context.Context, name string) ([]installsource.Shelf, error) {
	_, err := f.RemoveSource(ctx, name)
	return f.Shelves(), err
}

type fakeGatewayRequestRecords struct {
	config  types.RequestRecordConfig
	records []types.RequestRecord
}

func newFakeGatewayRequestRecords() *fakeGatewayRequestRecords {
	return &fakeGatewayRequestRecords{config: types.RequestRecordConfig{Limit: types.RequestRecordLimitDefault}}
}

func (f *fakeGatewayRequestRecords) LoadRequestRecordConfig(ctx context.Context) (types.RequestRecordConfig, error) {
	return f.config, nil
}

func (f *fakeGatewayRequestRecords) SaveRequestRecordConfig(ctx context.Context, config types.RequestRecordConfig) (types.RequestRecordConfig, error) {
	f.config = config
	return f.config, nil
}

func (f *fakeGatewayRequestRecords) ListRequestRecords(ctx context.Context) ([]types.RequestRecordSummary, error) {
	summaries := make([]types.RequestRecordSummary, 0, len(f.records))
	for _, record := range f.records {
		summaries = append(summaries, types.RequestRecordSummary{ID: record.ID, CreatedAt: record.CreatedAt, Method: record.Method, URL: record.URL, Status: record.ResponseStatus, DurationMs: record.DurationMs, Error: record.Error})
	}
	return summaries, nil
}

func (f *fakeGatewayRequestRecords) LoadRequestRecord(ctx context.Context, recordID string) (types.RequestRecord, error) {
	for _, record := range f.records {
		if record.ID == recordID {
			return record, nil
		}
	}
	return types.RequestRecord{}, errors.New("request record was not found")
}

type fakeGatewayReleaseSource struct {
	installations types.ArtifactInstallationList
	candidates    types.ArtifactCandidateList
	lastKind      string
}

func (f *fakeGatewayReleaseSource) ListInstallations(context.Context) (types.ArtifactInstallationList, error) {
	return f.installations, nil
}

func (f *fakeGatewayReleaseSource) ListCandidates(_ context.Context, kind string) (types.ArtifactCandidateList, error) {
	f.lastKind = kind
	return f.candidates, nil
}

type fakeGatewayHooks struct {
	library types.HookPromptLibrary
	order   []string
}

func (f *fakeGatewayHooks) LoadHookPromptLibrary(ctx context.Context) (types.HookPromptLibrary, error) {
	return f.library, nil
}

func (f *fakeGatewayHooks) SaveHookPromptLibrary(ctx context.Context, library types.HookPromptLibrary) (types.HookPromptLibrary, error) {
	f.library = library
	return f.library, nil
}

func (f *fakeGatewayHooks) ReorderHookPromptPresets(ctx context.Context, presetIDs []string) (types.HookPromptLibrary, error) {
	f.order = append([]string(nil), presetIDs...)
	return f.library, nil
}

type fakeGatewayPlaceholders struct {
	library types.PlaceholderLibrary
}

func (f *fakeGatewayPlaceholders) LoadPlaceholderLibrary(ctx context.Context) (types.PlaceholderLibrary, error) {
	return f.library, nil
}

func (f *fakeGatewayPlaceholders) SavePlaceholderLibrary(ctx context.Context, library types.PlaceholderLibrary) (types.PlaceholderLibrary, error) {
	f.library = library
	return f.library, nil
}

func (f *fakeGatewayPlaceholders) ReorderPlaceholders(ctx context.Context, names []string) (types.PlaceholderLibrary, error) {
	return f.library, nil
}

func (f *fakeGatewayPlaceholders) ResolveText(ctx context.Context, text string) (types.PlaceholderResolveResult, error) {
	return types.PlaceholderResolveResult{Text: text}, nil
}

func (f *fakeGatewayPlaceholders) Problems(ctx context.Context) ([]types.PlaceholderProblem, error) {
	return nil, nil
}

func (f *fakeGatewayPlaceholders) DependencyTree(ctx context.Context, name string) (types.PlaceholderDependencyNode, error) {
	return types.PlaceholderDependencyNode{Name: name}, nil
}

type fakeGatewaySystemPlugins struct {
	plugins         []types.SystemPluginSummary
	views           map[string]types.SystemPluginView
	lastImportBytes []byte
	order           []string
}

func (f *fakeGatewaySystemPlugins) ListPlugins(ctx context.Context) ([]types.SystemPluginSummary, error) {
	return f.plugins, nil
}

func (f *fakeGatewaySystemPlugins) ReorderPlugins(ctx context.Context, pluginIDs []string) error {
	f.order = append([]string(nil), pluginIDs...)
	return nil
}

func (f *fakeGatewaySystemPlugins) LoadPlugin(ctx context.Context, pluginID string) (types.SystemPluginView, error) {
	if f.views == nil {
		return types.SystemPluginView{}, nil
	}
	return f.views[pluginID], nil
}

func (f *fakeGatewaySystemPlugins) SavePluginUserConfig(ctx context.Context, pluginID string, config types.SystemPluginUserConfig) (types.SystemPluginView, error) {
	if f.views == nil {
		f.views = map[string]types.SystemPluginView{}
	}
	view := f.views[pluginID]
	view.ID = pluginID
	view.UserConfig = config.UserConfig
	f.views[pluginID] = view
	return view, nil
}

func (f *fakeGatewaySystemPlugins) EnablePlugin(ctx context.Context, pluginID string) (types.SystemPluginView, error) {
	if f.views == nil {
		f.views = map[string]types.SystemPluginView{}
	}
	view := f.views[pluginID]
	view.ID = pluginID
	view.Enabled = true
	f.views[pluginID] = view
	return view, nil
}

func (f *fakeGatewaySystemPlugins) DisablePlugin(ctx context.Context, pluginID string) (types.SystemPluginView, error) {
	if f.views == nil {
		f.views = map[string]types.SystemPluginView{}
	}
	view := f.views[pluginID]
	view.ID = pluginID
	view.Enabled = false
	f.views[pluginID] = view
	return view, nil
}

func (f *fakeGatewaySystemPlugins) AvailablePlaceholderInterfaces(ctx context.Context, library types.PlaceholderLibrary) ([]types.SystemPluginAvailablePlaceholderInterface, error) {
	return nil, nil
}

func (f *fakeGatewaySystemPlugins) CreatePlaceholderFromInterface(ctx context.Context, library types.PlaceholderLibrary, pluginID string, interfaceID string) (types.PlaceholderLibrary, error) {
	return library, nil
}

func (f *fakeGatewaySystemPlugins) InstallPlugin(ctx context.Context, pluginID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: pluginID}, Status: types.ArtifactStatusActive, CurrentVersion: "0.1.0", Installed: true}, nil
}

func (f *fakeGatewaySystemPlugins) ImportPluginPackage(ctx context.Context, archivePath string) (types.ArtifactInstallState, error) {
	if payload, err := os.ReadFile(archivePath); err == nil {
		f.lastImportBytes = payload
	}
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: "imported"}, Status: types.ArtifactStatusPreparing}, nil
}

func (f *fakeGatewaySystemPlugins) UpdatePlugin(ctx context.Context, pluginID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: pluginID}, Status: types.ArtifactStatusActive, CurrentVersion: "0.1.1", Installed: true}, nil
}

func (f *fakeGatewaySystemPlugins) PluginInstallState(ctx context.Context, pluginID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: pluginID}, Status: types.ArtifactStatusNotInstalled}, nil
}

func (f *fakeGatewaySystemPlugins) CancelPluginOperation(ctx context.Context, pluginID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: pluginID}, Status: types.ArtifactStatusCancelled}, nil
}

func (f *fakeGatewaySystemPlugins) ListPluginOperations(ctx context.Context) ([]types.ArtifactInstallState, error) {
	return []types.ArtifactInstallState{}, nil
}

func (f *fakeGatewaySystemPlugins) PluginActivity(ctx context.Context, pluginID string) (types.ArtifactActivityState, error) {
	return types.ArtifactActivityState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindPlugin, ID: pluginID}}, nil
}

type fakeGatewayWorkspaces struct {
	workspaces map[string]types.Workspace
	icons      map[string]types.WorkspaceIconContent
	order      []string
}

func newFakeGatewayWorkspaces() *fakeGatewayWorkspaces {
	return &fakeGatewayWorkspaces{workspaces: map[string]types.Workspace{}, icons: map[string]types.WorkspaceIconContent{}}
}

func (f *fakeGatewayWorkspaces) SaveWorkspace(ctx context.Context, workspace types.Workspace) error {
	f.workspaces[workspace.ID] = workspace
	return nil
}

func (f *fakeGatewayWorkspaces) LoadWorkspace(ctx context.Context, workspaceID string) (types.Workspace, error) {
	workspace, ok := f.workspaces[workspaceID]
	if !ok {
		return types.Workspace{}, errors.New("workspace missing")
	}
	return workspace, nil
}

func (f *fakeGatewayWorkspaces) ListWorkspaces(ctx context.Context) ([]types.WorkspaceSummary, error) {
	out := make([]types.WorkspaceSummary, 0, len(f.workspaces))
	for _, workspace := range f.workspaces {
		out = append(out, types.WorkspaceSummary{ID: workspace.ID, Name: workspace.Name, UpdatedAt: workspace.UpdatedAt})
	}
	return out, nil
}

func (f *fakeGatewayWorkspaces) ReorderWorkspaces(ctx context.Context, workspaceIDs []string) error {
	f.order = append([]string(nil), workspaceIDs...)
	return nil
}

func (f *fakeGatewayWorkspaces) PreviewWorkspacePrompt(ctx context.Context, workspace types.Workspace) (string, error) {
	return workspaceprompt.Content(workspace), nil
}

func (f *fakeGatewayWorkspaces) DeleteWorkspace(ctx context.Context, workspaceID string) error {
	delete(f.workspaces, workspaceID)
	return nil
}

func (f *fakeGatewayWorkspaces) SaveWorkspaceIcon(ctx context.Context, workspaceID string, content types.WorkspaceIconContent) error {
	f.icons[workspaceID] = content
	return nil
}

func (f *fakeGatewayWorkspaces) LoadWorkspaceIcon(ctx context.Context, workspaceID string) (types.WorkspaceIconContent, error) {
	content, ok := f.icons[workspaceID]
	if !ok {
		return types.WorkspaceIconContent{}, apperrors.New("workspace-system", "workspace.icon_not_found", "workspace icon missing")
	}
	return content, nil
}

func (f *fakeGatewayWorkspaces) DeleteWorkspaceIcon(ctx context.Context, workspaceID string) error {
	delete(f.icons, workspaceID)
	return nil
}

type fakeGatewaySessions struct {
	sessions  map[string]types.Session
	favorites types.SessionFavorites
	desks     types.SessionDesks
}

func newFakeGatewaySessions() *fakeGatewaySessions {
	return &fakeGatewaySessions{sessions: map[string]types.Session{}, favorites: types.SessionFavorites{Folders: []types.SessionFavoriteFolder{}, ChatRefsByFolderID: map[string][]types.SessionFavoriteChatRef{}}, desks: types.SessionDesks{Desks: []types.SessionDesk{{ID: types.DefaultSessionDeskID, Name: types.DefaultSessionDeskName, Items: []types.SessionDeskItem{}, CreatedAt: 1, UpdatedAt: 1}}}}
}

func (f *fakeGatewaySessions) CreateSession(ctx context.Context, roleID string, title string) (types.Session, error) {
	now := time.Now().UTC()
	session := types.Session{ID: "session-created", RoleID: roleID, Title: title, Status: string(types.RunStatusCreated), Messages: []types.Message{}, CreatedAt: now, LastActive: now}
	f.sessions[f.sessionKey(session)] = session
	return session, nil
}

func (f *fakeGatewaySessions) CreateWorkspaceSession(ctx context.Context, workspaceID string, roleID string, title string) (types.Session, error) {
	now := time.Now().UTC()
	session := types.Session{ID: "session-created", RoleID: roleID, WorkspaceID: workspaceID, Title: title, Status: string(types.RunStatusCreated), Messages: []types.Message{}, CreatedAt: now, LastActive: now}
	f.sessions[f.sessionKey(session)] = session
	return session, nil
}

func (f *fakeGatewaySessions) LoadSession(ctx context.Context, roleID string, sessionID string) (types.Session, error) {
	return f.sessions[roleID+"/"+sessionID], nil
}

func (f *fakeGatewaySessions) LoadWorkspaceSession(ctx context.Context, workspaceID string, roleID string, sessionID string) (types.Session, error) {
	return f.sessions["workspaces/"+workspaceID+"/"+roleID+"/"+sessionID], nil
}

func (f *fakeGatewaySessions) ListSessions(ctx context.Context, roleID string) ([]types.SessionSummary, error) {
	out := []types.SessionSummary{}
	for _, s := range f.sessions {
		if s.RoleID != roleID {
			continue
		}
		out = append(out, types.SessionSummary{ID: s.ID, RoleID: s.RoleID, Title: s.Title, Status: s.Status, LastActive: s.LastActive})
	}
	return out, nil
}

func (f *fakeGatewaySessions) ListWorkspaceSessions(ctx context.Context, workspaceID string, roleID string) ([]types.SessionSummary, error) {
	out := []types.SessionSummary{}
	for _, s := range f.sessions {
		if s.WorkspaceID != workspaceID || s.RoleID != roleID {
			continue
		}
		out = append(out, types.SessionSummary{ID: s.ID, RoleID: s.RoleID, WorkspaceID: s.WorkspaceID, Title: s.Title, Status: s.Status, LastActive: s.LastActive})
	}
	return out, nil
}

func (f *fakeGatewaySessions) DeleteSession(ctx context.Context, roleID string, sessionID string) error {
	delete(f.sessions, roleID+"/"+sessionID)
	return nil
}

func (f *fakeGatewaySessions) DeleteWorkspaceSession(ctx context.Context, workspaceID string, roleID string, sessionID string) error {
	delete(f.sessions, "workspaces/"+workspaceID+"/"+roleID+"/"+sessionID)
	return nil
}

func (f *fakeGatewaySessions) UpdateSessionTitle(ctx context.Context, roleID string, sessionID string, title string) (types.Session, error) {
	session := f.sessions[roleID+"/"+sessionID]
	session.Title = title
	session.UpdatedAt = time.Now().UTC()
	f.sessions[roleID+"/"+sessionID] = session
	return session, nil
}

func (f *fakeGatewaySessions) UpdateWorkspaceSessionTitle(ctx context.Context, workspaceID string, roleID string, sessionID string, title string) (types.Session, error) {
	session := f.sessions["workspaces/"+workspaceID+"/"+roleID+"/"+sessionID]
	session.Title = title
	session.UpdatedAt = time.Now().UTC()
	f.sessions["workspaces/"+workspaceID+"/"+roleID+"/"+sessionID] = session
	return session, nil
}

func (f *fakeGatewaySessions) UpdateSessionSettings(ctx context.Context, roleID string, sessionID string, patch types.SessionSettingsPatch) (types.Session, error) {
	return f.updateSessionSettingsByKey(roleID+"/"+sessionID, patch)
}

func (f *fakeGatewaySessions) UpdateWorkspaceSessionSettings(ctx context.Context, workspaceID string, roleID string, sessionID string, patch types.SessionSettingsPatch) (types.Session, error) {
	return f.updateSessionSettingsByKey("workspaces/"+workspaceID+"/"+roleID+"/"+sessionID, patch)
}

func (f *fakeGatewaySessions) updateSessionSettingsByKey(key string, patch types.SessionSettingsPatch) (types.Session, error) {
	session := f.sessions[key]
	if patch.StreamEnabled != nil {
		session.Metadata = types.PutStreamEnabledSessionMetadata(session.Metadata, *patch.StreamEnabled)
	}
	if patch.ReasoningEffort != nil {
		if session.Metadata == nil {
			session.Metadata = map[string]string{}
		}
		delete(session.Metadata, types.SessionMetadataReasoningEffort)
		if value := strings.TrimSpace(*patch.ReasoningEffort); value != "" {
			session.Metadata[types.SessionMetadataReasoningEffort] = value
		}
	}
	if patch.ModelOverride != nil {
		if strings.TrimSpace(patch.ModelOverride.ModelID) == "" {
			session.Metadata = types.ClearModelOverrideSessionMetadata(session.Metadata)
		} else {
			normalized, ok := types.NormalizeModelOverrideCoordinate(*patch.ModelOverride)
			if !ok {
				return types.Session{}, gatewayInvalid("session model override is incomplete", nil)
			}
			session.Metadata = types.PutModelOverrideSessionMetadata(session.Metadata, normalized)
		}
	}
	if patch.PermissionMode != nil {
		raw := strings.TrimSpace(*patch.PermissionMode)
		mode := types.CanonicalSessionPermissionMode(types.SessionPermissionMode(raw))
		if raw != "" && mode == "" {
			return types.Session{}, gatewayInvalid("session permission mode is invalid", nil)
		}
		session.Metadata = types.PutSessionPermissionMode(session.Metadata, mode)
	}
	session.UpdatedAt = time.Now().UTC()
	f.sessions[key] = session
	return session, nil
}

func (f *fakeGatewaySessions) UpdateSessionHookPrompt(ctx context.Context, roleID string, sessionID string, selection types.HookPromptSelection) (types.Session, error) {
	return f.updateSessionHookPromptByKey(roleID+"/"+sessionID, selection)
}

func (f *fakeGatewaySessions) UpdateWorkspaceSessionHookPrompt(ctx context.Context, workspaceID string, roleID string, sessionID string, selection types.HookPromptSelection) (types.Session, error) {
	return f.updateSessionHookPromptByKey("workspaces/"+workspaceID+"/"+roleID+"/"+sessionID, selection)
}

func (f *fakeGatewaySessions) updateSessionHookPromptByKey(key string, selection types.HookPromptSelection) (types.Session, error) {
	session := f.sessions[key]
	session.Metadata = types.PutHookPromptSessionMetadata(session.Metadata, selection)
	session.UpdatedAt = time.Now().UTC()
	f.sessions[key] = session
	return session, nil
}

func (f *fakeGatewaySessions) UpdateSessionMessage(ctx context.Context, roleID string, sessionID string, messageID string, patch types.SessionMessagePatch) (types.Message, error) {
	session := f.sessions[roleID+"/"+sessionID]
	updated := types.Message{}
	for i := range session.Messages {
		if session.Messages[i].ID == messageID {
			if patch.Content != nil {
				session.Messages[i].Content = *patch.Content
			}
			if patch.Parts != nil {
				session.Messages[i].Parts = append([]types.MessagePart(nil), (*patch.Parts)...)
			}
			session.Messages[i].UpdatedAt = time.Now().UTC()
			updated = session.Messages[i]
		}
	}
	f.sessions[roleID+"/"+sessionID] = session
	return updated, nil
}

func (f *fakeGatewaySessions) UpdateWorkspaceSessionMessage(ctx context.Context, workspaceID string, roleID string, sessionID string, messageID string, patch types.SessionMessagePatch) (types.Message, error) {
	return f.updateSessionMessageByKey("workspaces/"+workspaceID+"/"+roleID+"/"+sessionID, messageID, patch)
}

func (f *fakeGatewaySessions) DeleteSessionMessage(ctx context.Context, roleID string, sessionID string, messageID string) (types.Session, error) {
	session := f.sessions[roleID+"/"+sessionID]
	next := make([]types.Message, 0, len(session.Messages))
	for _, message := range session.Messages {
		if message.ID != messageID {
			next = append(next, message)
		}
	}
	session.Messages = next
	f.sessions[roleID+"/"+sessionID] = session
	return session, nil
}

func (f *fakeGatewaySessions) DeleteWorkspaceSessionMessage(ctx context.Context, workspaceID string, roleID string, sessionID string, messageID string) (types.Session, error) {
	return f.deleteSessionMessageByKey("workspaces/"+workspaceID+"/"+roleID+"/"+sessionID, messageID)
}

func (f *fakeGatewaySessions) DeleteSessionMessageSubtree(ctx context.Context, roleID string, sessionID string, messageID string) (types.Session, error) {
	return f.DeleteSessionMessage(ctx, roleID, sessionID, messageID)
}

func (f *fakeGatewaySessions) DeleteWorkspaceSessionMessageSubtree(ctx context.Context, workspaceID string, roleID string, sessionID string, messageID string) (types.Session, error) {
	return f.DeleteWorkspaceSessionMessage(ctx, workspaceID, roleID, sessionID, messageID)
}

func (f *fakeGatewaySessions) sessionKey(session types.Session) string {
	if strings.TrimSpace(session.WorkspaceID) != "" {
		return "workspaces/" + session.WorkspaceID + "/" + session.RoleID + "/" + session.ID
	}
	return session.RoleID + "/" + session.ID
}

func (f *fakeGatewaySessions) updateSessionMessageByKey(key string, messageID string, patch types.SessionMessagePatch) (types.Message, error) {
	session := f.sessions[key]
	updated := types.Message{}
	for i := range session.Messages {
		if session.Messages[i].ID == messageID {
			if patch.Content != nil {
				session.Messages[i].Content = *patch.Content
			}
			if patch.Parts != nil {
				session.Messages[i].Parts = append([]types.MessagePart(nil), (*patch.Parts)...)
			}
			session.Messages[i].UpdatedAt = time.Now().UTC()
			updated = session.Messages[i]
		}
	}
	f.sessions[key] = session
	return updated, nil
}

func (f *fakeGatewaySessions) deleteSessionMessageByKey(key string, messageID string) (types.Session, error) {
	session := f.sessions[key]
	next := make([]types.Message, 0, len(session.Messages))
	for _, message := range session.Messages {
		if message.ID != messageID {
			next = append(next, message)
		}
	}
	session.Messages = next
	f.sessions[key] = session
	return session, nil
}

func (f *fakeGatewaySessions) LoadSessionAttachmentImage(ctx context.Context, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", errors.New("path missing")
	}
	return "data:image/png;base64,iVBORw0KGgo=", nil
}

func (f *fakeGatewaySessions) LoadSessionFavorites(ctx context.Context) (types.SessionFavorites, error) {
	return f.favorites, nil
}

func (f *fakeGatewaySessions) SaveSessionFavorites(ctx context.Context, favorites types.SessionFavorites) (types.SessionFavorites, error) {
	f.favorites = favorites
	return f.favorites, nil
}

func (f *fakeGatewaySessions) LoadSessionDesks(ctx context.Context) (types.SessionDesks, error) {
	return f.desks, nil
}

func (f *fakeGatewaySessions) SaveSessionDesks(ctx context.Context, desks types.SessionDesks) (types.SessionDesks, error) {
	f.desks = desks
	return f.desks, nil
}

type fakeGatewayRuntime struct {
	mu                   sync.Mutex
	started              types.RunRequest
	runs                 map[string]types.RunState
	subscribers          []chan types.RunEvent
	conversationImage    types.ConversationImageConfig
	toolAutoAsync        types.ToolAutoAsyncConfig
	toolParallelLimit    types.ToolParallelLimitConfig
	toolParallelLimitSet bool
}

func newFakeGatewayRuntime() *fakeGatewayRuntime {
	return &fakeGatewayRuntime{runs: map[string]types.RunState{"run-1": {ID: "run-1", Status: types.RunStatusRunning}}}
}

func (f *fakeGatewayRuntime) StartRun(ctx context.Context, request types.RunRequest) (types.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = request
	state := types.RunState{ID: "run-1", RoleID: request.RoleID, Status: types.RunStatusCreated}
	f.runs[state.ID] = state
	return state, nil
}

func (f *fakeGatewayRuntime) SubmitToolConfirmation(ctx context.Context, confirmation types.ToolConfirmation) error {
	return nil
}
func (f *fakeGatewayRuntime) CancelRun(ctx context.Context, runID string) error { return nil }

func (f *fakeGatewayRuntime) GetRun(ctx context.Context, runID string) (types.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	state, ok := f.runs[runID]
	if !ok {
		return types.RunState{}, errors.New("missing")
	}
	return state, nil
}

func (f *fakeGatewayRuntime) ListActiveRuns(ctx context.Context) ([]types.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	runs := make([]types.RunState, 0, len(f.runs))
	for _, state := range f.runs {
		if state.Status == types.RunStatusCreated || state.Status == types.RunStatusRunning || state.Status == types.RunStatusWaitingConfirmation {
			runs = append(runs, state)
		}
	}
	return runs, nil
}

func (f *fakeGatewayRuntime) ListAsyncToolTasks(ctx context.Context, query types.AsyncToolTaskQuery) ([]types.AsyncToolTask, error) {
	return []types.AsyncToolTask{}, nil
}

func (f *fakeGatewayRuntime) LoadConversationImageConfig(ctx context.Context) (types.ConversationImageConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conversationImage == (types.ConversationImageConfig{}) {
		return types.DefaultConversationImageConfig(), nil
	}
	return f.conversationImage, nil
}

func (f *fakeGatewayRuntime) SaveConversationImageConfig(ctx context.Context, config types.ConversationImageConfig) (types.ConversationImageConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conversationImage = types.NormalizeConversationImageConfig(config)
	return f.conversationImage, nil
}

func (f *fakeGatewayRuntime) LoadToolAutoAsyncConfig(ctx context.Context) (types.ToolAutoAsyncConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.toolAutoAsync == (types.ToolAutoAsyncConfig{}) {
		return types.DefaultToolAutoAsyncConfig(), nil
	}
	return f.toolAutoAsync, nil
}

func (f *fakeGatewayRuntime) SaveToolAutoAsyncConfig(ctx context.Context, config types.ToolAutoAsyncConfig) (types.ToolAutoAsyncConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if config.TimeoutMs != 0 && !types.ToolAutoAsyncTimeoutMsValid(config.TimeoutMs) {
		return types.ToolAutoAsyncConfig{}, apperrors.New("agent-runtime-system", "runtime.invalid_request", "tool auto async timeout is out of range")
	}
	f.toolAutoAsync = types.NormalizeToolAutoAsyncConfig(config)
	return f.toolAutoAsync, nil
}

func (f *fakeGatewayRuntime) LoadToolParallelLimitConfig(ctx context.Context) (types.ToolParallelLimitConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.toolParallelLimitSet {
		return types.DefaultToolParallelLimitConfig(), nil
	}
	return f.toolParallelLimit, nil
}

func (f *fakeGatewayRuntime) SaveToolParallelLimitConfig(ctx context.Context, config types.ToolParallelLimitConfig) (types.ToolParallelLimitConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !types.ToolParallelLimitValid(config.MaxParallelTools) {
		return types.ToolParallelLimitConfig{}, apperrors.New("agent-runtime-system", "runtime.invalid_request", "max parallel tools must be at least 1")
	}
	f.toolParallelLimitSet = true
	f.toolParallelLimit = types.NormalizeToolParallelLimitConfig(config)
	f.toolParallelLimit.UpdatedAt = time.Now().UTC()
	return f.toolParallelLimit, nil
}

func (f *fakeGatewayRuntime) Subscribe(ctx context.Context) (<-chan types.RunEvent, func(), error) {
	ch := make(chan types.RunEvent, 16)
	f.mu.Lock()
	f.subscribers = append(f.subscribers, ch)
	f.mu.Unlock()
	unsubscribe := func() { close(ch) }
	return ch, unsubscribe, nil
}

func (f *fakeGatewayRuntime) waitSubscribers(t *testing.T, count int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		current := len(f.subscribers)
		f.mu.Unlock()
		if current >= count {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("runtime subscriber count did not reach %d", count)
}

func (f *fakeGatewayRuntime) publish(event types.RunEvent) {
	f.mu.Lock()
	subscribers := append([]chan types.RunEvent(nil), f.subscribers...)
	f.mu.Unlock()
	for _, ch := range subscribers {
		ch <- event
	}
}

type fakeGatewayRoles struct {
	roles   map[string]types.Role
	avatars map[string]string
	order   []string
}

func newFakeGatewayRoles() *fakeGatewayRoles {
	return &fakeGatewayRoles{roles: map[string]types.Role{}, avatars: map[string]string{}}
}
func (f *fakeGatewayRoles) SaveRole(ctx context.Context, role types.Role) error {
	f.roles[role.ID] = role
	return nil
}
func (f *fakeGatewayRoles) LoadRole(ctx context.Context, roleID string) (types.Role, error) {
	return f.roles[roleID], nil
}
func (f *fakeGatewayRoles) ListRoles(ctx context.Context) ([]types.RoleSummary, error) {
	roles := make([]types.RoleSummary, 0, len(f.roles))
	for _, role := range f.roles {
		roles = append(roles, types.RoleSummary{ID: role.ID, Name: role.Name})
	}
	return roles, nil
}
func (f *fakeGatewayRoles) ReorderRoles(ctx context.Context, roleIDs []string) error {
	f.order = append([]string(nil), roleIDs...)
	return nil
}
func (f *fakeGatewayRoles) DeleteRole(ctx context.Context, roleID string) error {
	delete(f.roles, roleID)
	delete(f.avatars, roleID)
	return nil
}
func (f *fakeGatewayRoles) SaveRoleAvatar(ctx context.Context, roleID string, dataURL string) error {
	f.avatars[roleID] = dataURL
	return nil
}
func (f *fakeGatewayRoles) LoadRoleAvatar(ctx context.Context, roleID string) (string, error) {
	return f.avatars[roleID], nil
}
func (f *fakeGatewayRoles) DeleteRoleAvatar(ctx context.Context, roleID string) error {
	delete(f.avatars, roleID)
	return nil
}

type fakeGatewayProviders struct {
	providers          map[string]types.Provider
	modelGroups        []types.ModelGroup
	modelRequestConfig types.ModelRequestConfig
	// strategies 是策略清单接口要转发的静态事实，由用例按需装配。
	strategies []types.RotationStrategyOption
	// capabilityProtocols / capabilityEfforts 是能力清单接口要转发的静态事实，由用例按需装配。
	capabilityProtocols []types.CapabilityOption
	capabilityEfforts   []types.CapabilityOption
	order               []string
}

func newFakeGatewayProviders() *fakeGatewayProviders {
	return &fakeGatewayProviders{providers: map[string]types.Provider{}}
}
func (f *fakeGatewayProviders) SaveProvider(ctx context.Context, provider types.Provider) error {
	f.providers[provider.ID] = provider
	return nil
}
func (f *fakeGatewayProviders) LoadProvider(ctx context.Context, providerID string) (types.Provider, error) {
	return f.providers[providerID], nil
}
func (f *fakeGatewayProviders) ListProviders(ctx context.Context) ([]types.ProviderSummary, error) {
	providers := make([]types.ProviderSummary, 0, len(f.providers))
	for _, provider := range f.providers {
		apiKeyCount := len(provider.APIKeys)
		enabledAPIKeyCount := 0
		for _, key := range provider.APIKeys {
			if key.Enabled {
				enabledAPIKeyCount++
			}
		}
		if apiKeyCount == 0 && provider.Key != "" {
			apiKeyCount = 1
			enabledAPIKeyCount = 1
		}
		providers = append(providers, types.ProviderSummary{ID: provider.ID, Name: provider.Name, Protocol: provider.Protocol, APIKeyCount: apiKeyCount, EnabledAPIKeyCount: enabledAPIKeyCount, RegisteredModelCount: len(provider.RegisteredModels)})
	}
	return providers, nil
}
func (f *fakeGatewayProviders) ReorderProviders(ctx context.Context, providerIDs []string) error {
	f.order = append([]string(nil), providerIDs...)
	return nil
}
func (f *fakeGatewayProviders) DeleteProvider(ctx context.Context, providerID string) error {
	delete(f.providers, providerID)
	return nil
}
func (f *fakeGatewayProviders) LoadModelRequestConfig(ctx context.Context) (types.ModelRequestConfig, error) {
	return f.modelRequestConfig, nil
}
func (f *fakeGatewayProviders) SaveModelRequestConfig(ctx context.Context, config types.ModelRequestConfig) (types.ModelRequestConfig, error) {
	f.modelRequestConfig = config
	return f.modelRequestConfig, nil
}
func (f *fakeGatewayProviders) LoadModelGroups(ctx context.Context) ([]types.ModelGroup, error) {
	return f.modelGroups, nil
}
func (f *fakeGatewayProviders) SaveModelGroups(ctx context.Context, groups []types.ModelGroup) ([]types.ModelGroup, error) {
	f.modelGroups = groups
	return f.modelGroups, nil
}
func (f *fakeGatewayProviders) RotationStrategies() []types.RotationStrategyOption {
	return f.strategies
}
func (f *fakeGatewayProviders) Capabilities() types.Capabilities {
	return types.Capabilities{Protocols: f.capabilityProtocols, ReasoningEfforts: f.capabilityEfforts}
}
func (f *fakeGatewayProviders) RefreshModels(ctx context.Context, providerID string) ([]types.ModelInfo, error) {
	return []types.ModelInfo{{ID: "gpt-4.1", Name: "GPT-4.1"}}, nil
}

type fakeGatewayTools struct {
	tools           map[string]types.ToolDefinition
	lastImportBytes []byte
	order           []string
}

func newFakeGatewayTools() *fakeGatewayTools {
	return &fakeGatewayTools{tools: map[string]types.ToolDefinition{}}
}
func (f *fakeGatewayTools) SaveTool(ctx context.Context, tool types.ToolDefinition) error {
	f.tools[tool.ID] = tool
	return nil
}
func (f *fakeGatewayTools) LoadTool(ctx context.Context, toolID string) (types.ToolDefinition, error) {
	return f.tools[toolID], nil
}
func (f *fakeGatewayTools) ListTools(ctx context.Context) ([]types.ToolSummary, error) {
	tools := make([]types.ToolSummary, 0, len(f.tools))
	for _, tool := range f.tools {
		tools = append(tools, types.ToolSummary{ID: tool.ID, Name: tool.Name, Description: tool.Description, Type: tool.Type})
	}
	return tools, nil
}

func (f *fakeGatewayTools) ReorderTools(ctx context.Context, toolIDs []string) error {
	f.order = append([]string(nil), toolIDs...)
	return nil
}

func (f *fakeGatewayTools) SaveToolUserSettings(ctx context.Context, toolID string, settings types.ToolUserSettings) (types.ToolDefinition, error) {
	tool := f.tools[toolID]
	tool.UserConfig = settings.UserConfig
	tool.PromptDescriptionOverride = settings.PromptDescriptionOverride
	for _, write := range settings.ConfigFiles {
		path := write.Path
		if write.Deleted {
			files := tool.ConfigFiles[:0]
			for _, file := range tool.ConfigFiles {
				if file.Path != path {
					files = append(files, file)
				}
			}
			tool.ConfigFiles = files
			continue
		}
		replaced := false
		for index := range tool.ConfigFiles {
			if tool.ConfigFiles[index].Path == path {
				tool.ConfigFiles[index].Content = write.Content
				replaced = true
				break
			}
		}
		if !replaced {
			tool.ConfigFiles = append(tool.ConfigFiles, types.ToolConfigFile{Path: path, Content: write.Content})
		}
	}
	f.tools[toolID] = tool
	return tool, nil
}

func (f *fakeGatewayTools) LoadToolConfigFiles(ctx context.Context, toolID string) ([]types.ToolConfigFile, error) {
	return f.tools[toolID].ConfigFiles, nil
}

func (f *fakeGatewayTools) LoadToolWorkDirectoryConfig(ctx context.Context) (types.ToolWorkDirectoryConfig, error) {
	return types.ToolWorkDirectoryConfig{Directory: types.DefaultToolWorkDirectory()}, nil
}

func (f *fakeGatewayTools) SaveToolWorkDirectoryConfig(ctx context.Context, config types.ToolWorkDirectoryConfig) (types.ToolWorkDirectoryConfig, error) {
	config.Directory = types.NormalizeToolWorkDirectory(config.Directory)
	return config, nil
}

func (f *fakeGatewayTools) InstallTool(ctx context.Context, toolID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: toolID}, Status: types.ArtifactStatusActive, CurrentVersion: "0.1.0", Installed: true}, nil
}

func (f *fakeGatewayTools) ImportToolPackage(ctx context.Context, archivePath string) (types.ArtifactInstallState, error) {
	if payload, err := os.ReadFile(archivePath); err == nil {
		f.lastImportBytes = payload
	}
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: "imported"}, Status: types.ArtifactStatusPreparing}, nil
}

func (f *fakeGatewayTools) UpdateTool(ctx context.Context, toolID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: toolID}, Status: types.ArtifactStatusActive, CurrentVersion: "0.1.1", Installed: true}, nil
}

func (f *fakeGatewayTools) ToolInstallState(ctx context.Context, toolID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: toolID}, Status: types.ArtifactStatusNotInstalled}, nil
}

func (f *fakeGatewayTools) CancelToolOperation(ctx context.Context, toolID string) (types.ArtifactInstallState, error) {
	return types.ArtifactInstallState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: toolID}, Status: types.ArtifactStatusCancelled}, nil
}

func (f *fakeGatewayTools) ListToolOperations(ctx context.Context) ([]types.ArtifactInstallState, error) {
	return []types.ArtifactInstallState{}, nil
}

func (f *fakeGatewayTools) ToolActivity(ctx context.Context, toolID string) (types.ArtifactActivityState, error) {
	return types.ArtifactActivityState{Artifact: types.ReleaseArtifactIdentity{Kind: types.ReleaseArtifactKindTool, ID: toolID}}, nil
}

func (f *fakeGatewayTools) StopToolExecution(ctx context.Context, toolID string) (types.ToolStopResult, error) {
	return types.ToolStopResult{Terminated: 1}, nil
}

type fakeGatewayStickers struct {
	categories        map[string]map[string]types.StickerItem
	images            map[string]string
	config            types.StickerNamingConfig
	mermaid           types.MermaidFixConfig
	title             types.ChatTitleNamingConfig
	compressionConfig types.ContextCompressionConfig
	categoryOrder     []string
	itemOrders        map[string][]string
}

func newFakeGatewayStickers() *fakeGatewayStickers {
	now := time.Now().UTC()
	return &fakeGatewayStickers{
		categories: map[string]map[string]types.StickerItem{},
		images:     map[string]string{},
		config:     types.StickerNamingConfig{Enabled: true, Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, SystemPrompt: types.DefaultStickerNamingSystemPrompt, UpdatedAt: now},
		mermaid:    types.MermaidFixConfig{Enabled: true, Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, SystemPrompt: types.DefaultMermaidFixSystemPrompt, UpdatedAt: now},
		title:      types.ChatTitleNamingConfig{Enabled: true, Coordinate: types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"}, SystemPrompt: types.DefaultChatTitleNamingSystemPrompt, UpdatedAt: now},
		compressionConfig: types.ContextCompressionConfig{
			Coordinate:           types.ModelCoordinate{ProviderID: "openai-main", ModelID: "gpt-4.1"},
			RetainRecentMessages: types.DefaultContextCompressionRetainRecentMessages,
			UpdatedAt:            now,
		},
	}
}

func (f *fakeGatewayStickers) CreateStickerCategory(ctx context.Context, categoryName string) (types.StickerCategory, error) {
	name := strings.TrimSpace(categoryName)
	if name == "" {
		return types.StickerCategory{}, errors.New("category missing")
	}
	if f.categories[name] == nil {
		f.categories[name] = map[string]types.StickerItem{}
	}
	return types.StickerCategory{Name: name, Items: []types.StickerItem{}, UpdatedAt: time.Now().UTC()}, nil
}

func (f *fakeGatewayStickers) ListStickerCategories(ctx context.Context) ([]types.StickerCategorySummary, error) {
	summaries := make([]types.StickerCategorySummary, 0, len(f.categories))
	for name, items := range f.categories {
		summaries = append(summaries, types.StickerCategorySummary{Name: name, Count: len(items), UpdatedAt: time.Now().UTC()})
	}
	return summaries, nil
}

func (f *fakeGatewayStickers) ReorderStickerCategories(ctx context.Context, names []string) error {
	f.categoryOrder = append([]string(nil), names...)
	return nil
}

func (f *fakeGatewayStickers) LoadStickerCategory(ctx context.Context, categoryName string) (types.StickerCategory, error) {
	name := strings.TrimSpace(categoryName)
	itemsByName := f.categories[name]
	items := make([]types.StickerItem, 0, len(itemsByName))
	for _, item := range itemsByName {
		items = append(items, item)
	}
	return types.StickerCategory{Name: name, Items: items, UpdatedAt: time.Now().UTC()}, nil
}

func (f *fakeGatewayStickers) LoadStickerLibrary(ctx context.Context) (types.StickerLibrary, error) {
	summaries, _ := f.ListStickerCategories(ctx)
	library := types.StickerLibrary{Categories: summaries, Map: map[string][]types.StickerItem{}, UpdatedAt: time.Now().UTC()}
	for _, summary := range summaries {
		category, _ := f.LoadStickerCategory(ctx, summary.Name)
		library.Map[summary.Name] = category.Items
	}
	return library, nil
}

func (f *fakeGatewayStickers) AddSticker(ctx context.Context, categoryName string, stickerName string, dataURL string) (types.StickerItem, error) {
	categoryName = strings.TrimSpace(categoryName)
	stickerName = strings.TrimSpace(stickerName)
	if f.categories[categoryName] == nil {
		f.categories[categoryName] = map[string]types.StickerItem{}
	}
	item := types.StickerItem{ID: "sticker-1", Name: stickerName, RelPath: "stickers/" + categoryName + "/sticker-1/image.png", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	f.categories[categoryName][stickerName] = item
	f.images[item.RelPath] = dataURL
	return item, nil
}

func (f *fakeGatewayStickers) ReorderStickers(ctx context.Context, categoryName string, names []string) error {
	if f.itemOrders == nil {
		f.itemOrders = map[string][]string{}
	}
	f.itemOrders[categoryName] = append([]string(nil), names...)
	return nil
}

func (f *fakeGatewayStickers) RenameSticker(ctx context.Context, categoryName string, oldStickerName string, newStickerName string) (types.StickerItem, error) {
	items := f.categories[strings.TrimSpace(categoryName)]
	item := items[strings.TrimSpace(oldStickerName)]
	delete(items, strings.TrimSpace(oldStickerName))
	item.Name = strings.TrimSpace(newStickerName)
	item.UpdatedAt = time.Now().UTC()
	items[item.Name] = item
	return item, nil
}

func (f *fakeGatewayStickers) DeleteSticker(ctx context.Context, categoryName string, stickerName string) error {
	delete(f.categories[strings.TrimSpace(categoryName)], strings.TrimSpace(stickerName))
	return nil
}

func (f *fakeGatewayStickers) DeleteStickerCategory(ctx context.Context, categoryName string) error {
	delete(f.categories, strings.TrimSpace(categoryName))
	return nil
}

func (f *fakeGatewayStickers) LoadStickerImage(ctx context.Context, relPath string) (string, error) {
	return f.images[strings.TrimSpace(relPath)], nil
}

func (f *fakeGatewayStickers) LoadStickerNamingConfig(ctx context.Context) (types.StickerNamingConfig, error) {
	return f.config, nil
}

func (f *fakeGatewayStickers) SaveStickerNamingConfig(ctx context.Context, config types.StickerNamingConfig) (types.StickerNamingConfig, error) {
	f.config = config
	return f.config, nil
}

func (f *fakeGatewayStickers) LoadMermaidFixConfig(ctx context.Context) (types.MermaidFixConfig, error) {
	return f.mermaid, nil
}

func (f *fakeGatewayStickers) SaveMermaidFixConfig(ctx context.Context, config types.MermaidFixConfig) (types.MermaidFixConfig, error) {
	f.mermaid = config
	return f.mermaid, nil
}

func (f *fakeGatewayStickers) LoadChatTitleNamingConfig(ctx context.Context) (types.ChatTitleNamingConfig, error) {
	return f.title, nil
}

func (f *fakeGatewayStickers) SaveChatTitleNamingConfig(ctx context.Context, config types.ChatTitleNamingConfig) (types.ChatTitleNamingConfig, error) {
	f.title = config
	return f.title, nil
}

func (f *fakeGatewayStickers) LoadContextCompressionConfig(ctx context.Context) (types.ContextCompressionConfig, error) {
	return f.compressionConfig, nil
}

func (f *fakeGatewayStickers) SaveContextCompressionConfig(ctx context.Context, config types.ContextCompressionConfig) (types.ContextCompressionConfig, error) {
	f.compressionConfig = config
	return f.compressionConfig, nil
}

type fakeGatewayAssist struct {
	stickers      *fakeGatewayStickers
	lastChatTitle types.ChatTitleRequest
	lastMermaid   types.MermaidFixRequest
}

func (f *fakeGatewayAssist) GenerateStickerName(ctx context.Context, request types.StickerNameRequest) (types.StickerNameResult, error) {
	if !f.stickers.config.Enabled {
		return types.StickerNameResult{}, errors.New("disabled")
	}
	item, err := f.stickers.RenameSticker(ctx, request.CategoryName, request.StickerName, "AI 命名")
	if err != nil {
		return types.StickerNameResult{}, err
	}
	return types.StickerNameResult{Name: item.Name, Sticker: item, Changed: true}, nil
}

func (f *fakeGatewayAssist) GenerateChatTitle(ctx context.Context, request types.ChatTitleRequest) (types.ChatTitleResult, error) {
	f.lastChatTitle = request
	if !f.stickers.title.Enabled {
		return types.ChatTitleResult{}, errors.New("disabled")
	}
	return types.ChatTitleResult{Title: "AI 标题"}, nil
}

func (f *fakeGatewayAssist) FixMermaidInMessage(ctx context.Context, request types.MermaidFixRequest) (types.MermaidFixResult, error) {
	f.lastMermaid = request
	if !f.stickers.mermaid.Enabled {
		return types.MermaidFixResult{}, errors.New("disabled")
	}
	return types.MermaidFixResult{MessageID: request.MessageID, MermaidSource: "graph TD\nA-->B", UpdatedContent: "```mermaid\ngraph TD\nA-->B\n```"}, nil
}

func decodeResponseData[T any](t *testing.T, body string) T {
	t.Helper()
	var payload struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("json decode failed: %v", err)
	}
	return payload.Data
}

type fakeGatewayPromptLibraries struct {
	library   types.PromptLibrary
	scope     string
	ownerID   string
	deletedID string
}

func newFakeGatewayPromptLibraries() *fakeGatewayPromptLibraries {
	return &fakeGatewayPromptLibraries{library: types.PromptLibrary{Prompts: []types.Prompt{}}}
}

func (f *fakeGatewayPromptLibraries) LoadPromptLibrary(ctx context.Context, scope string, ownerID string) (types.PromptLibrary, error) {
	f.scope, f.ownerID = scope, ownerID
	return f.library, nil
}

func (f *fakeGatewayPromptLibraries) SavePromptLibrary(ctx context.Context, scope string, ownerID string, library types.PromptLibrary) (types.PromptLibrary, error) {
	f.scope, f.ownerID, f.library = scope, ownerID, library
	return f.library, nil
}

func (f *fakeGatewayPromptLibraries) DeletePrompt(ctx context.Context, scope string, ownerID string, promptID string) (types.PromptLibrary, error) {
	f.scope, f.ownerID, f.deletedID = scope, ownerID, promptID
	remaining := make([]types.Prompt, 0, len(f.library.Prompts))
	for _, prompt := range f.library.Prompts {
		if prompt.ID != promptID {
			remaining = append(remaining, prompt)
		}
	}
	f.library = types.PromptLibrary{Prompts: remaining}
	return f.library, nil
}

type fakeGatewayPromptFolders struct {
	library  types.PromptFolderLibrary
	scope    string
	ownerID  string
	folderID string
	promptID string
	name     string
	parentID string
	order    []string
}

func newFakeGatewayPromptFolders() *fakeGatewayPromptFolders {
	return &fakeGatewayPromptFolders{library: types.PromptFolderLibrary{RootFolderIDs: []string{}, Folders: []types.PromptFolder{}}}
}

func (f *fakeGatewayPromptFolders) LoadPromptFolders(ctx context.Context, scope string, ownerID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID = scope, ownerID
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) SavePromptFolders(ctx context.Context, scope string, ownerID string, library types.PromptFolderLibrary) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.library = scope, ownerID, library
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) DeletePromptFolder(ctx context.Context, scope string, ownerID string, folderID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.folderID = scope, ownerID, folderID
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) RenamePromptFolder(ctx context.Context, scope string, ownerID string, folderID string, name string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.folderID, f.name = scope, ownerID, folderID, name
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) ReorderPromptFolderEntries(ctx context.Context, scope string, ownerID string, parentID string, entryOrder []string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.parentID, f.order = scope, ownerID, parentID, entryOrder
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) AddPromptToFolder(ctx context.Context, scope string, ownerID string, folderID string, promptID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.folderID, f.promptID = scope, ownerID, folderID, promptID
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) RemovePromptFromFolder(ctx context.Context, scope string, ownerID string, folderID string, promptID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.folderID, f.promptID = scope, ownerID, folderID, promptID
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) MovePromptFolder(ctx context.Context, scope string, ownerID string, folderID string, fromParentID string, toParentID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.folderID, f.parentID = scope, ownerID, folderID, toParentID
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) AddFolderToFolder(ctx context.Context, scope string, ownerID string, folderID string, parentID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.folderID, f.parentID = scope, ownerID, folderID, parentID
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) MovePromptToFolder(ctx context.Context, scope string, ownerID string, promptID string, fromFolderID string, toFolderID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.promptID, f.folderID, f.parentID = scope, ownerID, promptID, fromFolderID, toFolderID
	return f.library, nil
}

func (f *fakeGatewayPromptFolders) RemoveFolderFromParent(ctx context.Context, scope string, ownerID string, folderID string, parentID string) (types.PromptFolderLibrary, error) {
	f.scope, f.ownerID, f.folderID, f.parentID = scope, ownerID, folderID, parentID
	return f.library, nil
}

// fakeGatewayTaskTrees 只记录网关搬运过来的作用域、归属与参数，判定规矩留给存储层。
type fakeGatewayTaskTrees struct {
	tree       types.TaskTree
	scope      string
	ownerID    string
	parentID   string
	taskID     string
	toParentID string
	node       types.TaskNode
	order      []string
}

func newFakeGatewayTaskTrees() *fakeGatewayTaskTrees {
	return &fakeGatewayTaskTrees{tree: types.TaskTree{Tasks: []types.TaskNode{}}}
}

func (f *fakeGatewayTaskTrees) LoadTaskTree(ctx context.Context, scope string, ownerID string) (types.TaskTree, error) {
	f.scope, f.ownerID = scope, ownerID
	return f.tree, nil
}

func (f *fakeGatewayTaskTrees) SaveTaskTree(ctx context.Context, scope string, ownerID string, tree types.TaskTree) (types.TaskTree, error) {
	f.scope, f.ownerID, f.tree = scope, ownerID, tree
	return f.tree, nil
}

func (f *fakeGatewayTaskTrees) CreateTaskNode(ctx context.Context, scope string, ownerID string, parentID string, node types.TaskNode) (types.TaskTree, error) {
	f.scope, f.ownerID, f.parentID, f.node = scope, ownerID, parentID, node
	return f.tree, nil
}

func (f *fakeGatewayTaskTrees) DeleteTaskNode(ctx context.Context, scope string, ownerID string, taskID string) (types.TaskTree, error) {
	f.scope, f.ownerID, f.taskID = scope, ownerID, taskID
	return f.tree, nil
}

func (f *fakeGatewayTaskTrees) MoveTaskNode(ctx context.Context, scope string, ownerID string, taskID string, toParentID string) (types.TaskTree, error) {
	f.scope, f.ownerID, f.taskID, f.toParentID = scope, ownerID, taskID, toParentID
	return f.tree, nil
}

func (f *fakeGatewayTaskTrees) ReorderTaskChildren(ctx context.Context, scope string, ownerID string, parentID string, taskIDs []string) (types.TaskTree, error) {
	f.scope, f.ownerID, f.parentID, f.order = scope, ownerID, parentID, taskIDs
	return f.tree, nil
}
