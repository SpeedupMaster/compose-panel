package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"compose-panel/internal/docker"
	"compose-panel/internal/notify"
)

// Panel self-update.
//
// The panel finds its own container, compares the image it runs with the
// registry, and upgrades by pulling the new image and starting a short-lived
// helper container from it. The helper runs `docker compose up -d --no-deps
// <service>` in the panel's compose project directory on the host, which
// replaces the panel container; the new panel then reads the helper's exit
// status and log, records the outcome and removes the helper.

const (
	selfUpdateStateKey   = "self_update_state"   // last registry check (JSON)
	selfUpdatePendingKey = "self_update_pending" // upgrade handed over to the helper (JSON)
	selfUpdateLastKey    = "self_update_last"    // outcome of the last upgrade (JSON)

	updaterLabel = "panel.updater"

	// defaultUpstreamImage is only used to look up the newest release number
	// for panels built from source, which have no registry of their own.
	defaultUpstreamImage = "ghcr.io/speedupmaster/compose-panel:latest"
)

// selfInfo describes the panel's own container and whether it can upgrade itself.
type selfInfo struct {
	ContainerID   string
	ContainerName string
	ImageRef      string
	ImageID       string
	RepoDigests   []string
	Source        string // org.opencontainers.image.source of the running image
	Project       string
	Service       string
	WorkingDir    string
	ConfigFiles   []string
	EnvFiles      []string
	DockerSock    string // host path of the Docker socket mounted into the panel
	Pinned        bool   // tag is a fixed release such as 1.2.3
	LocalBuild    bool   // image was built from source on this host
	Supported     bool
	Reason        string
}

type selfUpdateState struct {
	CheckedAt     int64  `json:"checkedAt"`
	Image         string `json:"image"`
	RemoteDigest  string `json:"remoteDigest"`
	LatestVersion string `json:"latestVersion"`
	Error         string `json:"error,omitempty"`
	Notified      string `json:"notified,omitempty"`
}

type selfUpdatePending struct {
	JobID       string `json:"jobId"`
	HelperID    string `json:"helperId"`
	HelperName  string `json:"helperName"`
	FromVersion string `json:"fromVersion"`
	FromImage   string `json:"fromImage"`
	ToImage     string `json:"toImage"`
	ToVersion   string `json:"toVersion"`
	Actor       string `json:"actor"`
	StartedAt   int64  `json:"startedAt"`
}

type selfUpdateResult struct {
	OK          bool   `json:"ok"`
	FromVersion string `json:"fromVersion"`
	ToVersion   string `json:"toVersion"`
	Actor       string `json:"actor"`
	StartedAt   int64  `json:"startedAt"`
	FinishedAt  int64  `json:"finishedAt"`
	Error       string `json:"error,omitempty"`
	Log         string `json:"log,omitempty"`
}

var (
	releaseTagRe   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	containerIDRe  = regexp.MustCompile(`/containers/([0-9a-f]{64})/`)
	errSelfMissing = errors.New("未找到面板自身的容器")
)

func parseRelease(v string) ([3]int, bool) {
	m := releaseTagRe.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

// releaseNewer reports whether version b is a higher release than a.
func releaseNewer(a, b string) bool {
	va, oka := parseRelease(a)
	vb, okb := parseRelease(b)
	if !okb {
		return false
	}
	if !oka {
		return true
	}
	for i := 0; i < 3; i++ {
		if vb[i] != va[i] {
			return vb[i] > va[i]
		}
	}
	return false
}

func latestRelease(tags []string) string {
	best := ""
	for _, t := range tags {
		if _, ok := parseRelease(t); ok && (best == "" || releaseNewer(best, t)) {
			best = t
		}
	}
	return strings.TrimPrefix(best, "v")
}

func imageTag(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		return name[i+1:]
	}
	return "latest"
}

// selfContainerCandidates returns IDs or names that may identify the panel's
// own container: the hostname (Docker defaults it to the short container ID)
// and any container ID found in the mount table.
func selfContainerCandidates() []string {
	var out []string
	if h, err := os.Hostname(); err == nil && h != "" {
		out = append(out, h)
	}
	if b, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		seen := map[string]bool{}
		for _, m := range containerIDRe.FindAllStringSubmatch(string(b), -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	return out
}

func (s *Server) findSelfContainer(ctx context.Context) (*docker.ContainerJSON, error) {
	for _, id := range selfContainerCandidates() {
		c, err := s.dk.InspectContainer(ctx, id)
		if err != nil {
			continue
		}
		for _, m := range c.Mounts {
			if path.Clean(m.Destination) == path.Clean(s.cfg.DataDir) {
				return c, nil
			}
		}
	}
	return nil, errSelfMissing
}

func splitLabelList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// detectSelf inspects the panel's own container, caching the answer briefly
// because the sidebar badge asks on every /api/auth/me.
func (s *Server) detectSelf(ctx context.Context) *selfInfo {
	s.selfMu.Lock()
	if s.selfCache != nil && time.Since(s.selfCachedAt) < time.Minute {
		si := s.selfCache
		s.selfMu.Unlock()
		return si
	}
	s.selfMu.Unlock()
	si := s.inspectSelf(ctx)
	s.selfMu.Lock()
	s.selfCache, s.selfCachedAt = si, time.Now()
	s.selfMu.Unlock()
	return si
}

func (s *Server) inspectSelf(ctx context.Context) *selfInfo {
	c, err := s.findSelfContainer(ctx)
	if err != nil {
		return &selfInfo{Reason: "面板没有运行在 Docker 容器中（或无法识别自身容器），请手动升级"}
	}
	l := c.Config.Labels
	si := &selfInfo{
		ContainerID:   c.Id,
		ContainerName: strings.TrimPrefix(c.Name, "/"),
		ImageRef:      c.Config.Image,
		ImageID:       c.Image,
		Project:       l["com.docker.compose.project"],
		Service:       l["com.docker.compose.service"],
		WorkingDir:    l["com.docker.compose.project.working_dir"],
		ConfigFiles:   splitLabelList(l["com.docker.compose.project.config_files"]),
		EnvFiles:      splitLabelList(l["com.docker.compose.project.environment_file"]),
	}
	if img, err := s.dk.InspectImage(ctx, c.Image); err == nil {
		si.RepoDigests = repoDigestsFor(si.ImageRef, img.RepoDigests)
		si.Source = img.Config.Labels["org.opencontainers.image.source"]
		// `docker compose build` labels the images it builds. With the
		// containerd image store even local builds have a repo digest, so
		// this label is what tells a source build apart.
		if img.Config.Labels["com.docker.compose.project"] != "" {
			si.RepoDigests = nil
		}
	}
	sockDest := "/var/run/docker.sock"
	if strings.HasPrefix(s.cfg.DockerHost, "unix://") {
		sockDest = strings.TrimPrefix(s.cfg.DockerHost, "unix://")
	}
	for _, m := range c.Mounts {
		if m.Type == "bind" && path.Clean(m.Destination) == path.Clean(sockDest) {
			si.DockerSock = m.Source
		}
	}
	_, si.Pinned = parseRelease(imageTag(si.ImageRef))
	switch {
	case si.Project == "" || si.Service == "" || si.WorkingDir == "" || len(si.ConfigFiles) == 0:
		si.Reason = "面板容器不是通过 docker compose 启动的，请手动升级"
	case strings.Contains(si.ImageRef, "@sha256:"):
		si.Reason = "面板镜像固定了 digest（" + si.ImageRef + "），请修改 compose 文件后手动升级"
	case len(si.RepoDigests) == 0:
		si.LocalBuild = true
		si.Reason = "面板镜像 " + si.ImageRef + " 是本地构建的，请在源码目录 git pull 后执行 docker compose up -d --build"
	case si.Pinned:
		si.Reason = "面板镜像标签固定为 " + imageTag(si.ImageRef) + "，如需升级请修改 .env 中的 PANEL_IMAGE 后执行 docker compose up -d"
	case si.DockerSock == "":
		si.Reason = "面板没有以绑定挂载方式访问 Docker socket，无法启动升级助手，请手动升级"
	default:
		si.Supported = true
	}
	return si
}

// repoDigestsFor keeps the repo digests that belong to ref's repository. An
// image built locally and pushed somewhere else has repo digests too, but
// none for the reference the panel was started with.
func repoDigestsFor(ref string, digests []string) []string {
	host, repo := docker.SplitImageRef(ref)
	var out []string
	for _, d := range digests {
		name, _, ok := strings.Cut(d, "@")
		if !ok {
			continue
		}
		if h, r := docker.SplitImageRef(name); h == host && r == repo {
			out = append(out, d)
		}
	}
	return out
}

func (si *selfInfo) runsDigest(d string) bool {
	if d == "" {
		return false
	}
	for _, rd := range si.RepoDigests {
		if strings.HasSuffix(rd, "@"+d) {
			return true
		}
	}
	return false
}

func (si *selfInfo) manualCommand() string {
	if si.WorkingDir == "" {
		return "cd /opt/compose-panel/deploy && docker compose pull && docker compose up -d"
	}
	svc := si.Service
	if svc == "" {
		svc = "panel"
	}
	if si.LocalBuild {
		return fmt.Sprintf("cd %s && git pull && docker compose up -d --build %s", si.WorkingDir, svc)
	}
	return fmt.Sprintf("cd %s && docker compose pull %s && docker compose up -d %s", si.WorkingDir, svc, svc)
}

func (s *Server) loadJSONSetting(key string, v any) bool {
	raw := s.setting(key, "")
	return raw != "" && json.Unmarshal([]byte(raw), v) == nil
}

func (s *Server) saveJSONSetting(key string, v any) {
	b, _ := json.Marshal(v)
	s.setSetting(key, string(b))
}

// ---------- checking ----------

// checkSelfUpdate asks the registry for the current digest of the panel's
// image and for the newest release tag, and stores the result.
func (s *Server) checkSelfUpdate(ctx context.Context) (*selfInfo, selfUpdateState) {
	si := s.detectSelf(ctx)
	var prev selfUpdateState
	s.loadJSONSetting(selfUpdateStateKey, &prev)
	st := selfUpdateState{CheckedAt: time.Now().Unix(), Image: si.ImageRef, Notified: prev.Notified}
	if prev.Image != si.ImageRef {
		st.Notified = ""
	}

	var errs []string
	canQuery := si.ImageRef != "" && len(si.RepoDigests) > 0 && !strings.Contains(si.ImageRef, "@")
	if canQuery {
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		d, err := s.dk.DistributionDigest(dctx, si.ImageRef, s.registryAuth(registryHost(si.ImageRef)))
		cancel()
		if err != nil {
			errs = append(errs, "查询镜像 digest 失败："+err.Error())
		}
		st.RemoteDigest = d
	}
	tagsRef := defaultUpstreamImage
	if canQuery {
		tagsRef = si.ImageRef
	}
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	tags, err := docker.RegistryTags(tctx, &http.Client{Timeout: 30 * time.Second}, tagsRef, s.registryAuth(registryHost(tagsRef)))
	cancel()
	if err != nil {
		errs = append(errs, "查询版本列表失败："+err.Error())
	}
	st.LatestVersion = latestRelease(tags)
	st.Error = strings.Join(errs, "；")

	if v := s.selfUpdateView(si, st); v["updateAvailable"] == true {
		key := st.RemoteDigest + "|" + st.LatestVersion
		if st.Notified != key {
			st.Notified = key
			body := fmt.Sprintf("当前版本 v%s", Version)
			if st.LatestVersion != "" && st.LatestVersion != Version {
				body += fmt.Sprintf("，最新版本 v%s", st.LatestVersion)
			}
			body += "。可在「设置 → 系统信息」中一键升级。"
			s.notify.Emit(notify.Event{Type: "image_update", Title: "Compose Panel 有新版本", Body: body, Target: "compose-panel", Link: "/settings#system"})
		}
	}
	s.saveJSONSetting(selfUpdateStateKey, st)
	return si, st
}

func (s *Server) scheduledSelfUpdateCheck() {
	ctx, cancel := context.WithTimeout(s.bgCtx, 2*time.Minute)
	defer cancel()
	if _, st := s.checkSelfUpdate(ctx); st.Error != "" {
		slog.Warn("panel update check", "err", st.Error)
	}
}

// selfUpdateView builds the API response for the panel's update status.
func (s *Server) selfUpdateView(si *selfInfo, st selfUpdateState) map[string]any {
	if st.Image != si.ImageRef {
		st = selfUpdateState{} // stored check was for another image; ignore it
	}
	digestUpdate := si.Supported && st.RemoteDigest != "" && !si.runsDigest(st.RemoteDigest)
	newer := releaseNewer(Version, st.LatestVersion)
	out := map[string]any{
		"currentVersion":  Version,
		"image":           si.ImageRef,
		"supported":       si.Supported,
		"reason":          si.Reason,
		"pinned":          si.Pinned,
		"latestVersion":   st.LatestVersion,
		"newerRelease":    newer,
		"remoteDigest":    st.RemoteDigest,
		"updateAvailable": digestUpdate || (!si.Supported && newer),
		"checkedAt":       st.CheckedAt,
		"error":           st.Error,
		"workingDir":      si.WorkingDir,
		"manualCommand":   si.manualCommand(),
		"upgrading":       s.setting(selfUpdatePendingKey, "") != "" || s.jobs.HasLiveKind("panel.update"),
	}
	if len(si.RepoDigests) > 0 {
		_, d, _ := strings.Cut(si.RepoDigests[0], "@")
		out["localDigest"] = d
	}
	if src := strings.TrimSuffix(si.Source, ".git"); strings.HasPrefix(src, "https://github.com/") {
		out["source"] = src
		if _, ok := parseRelease(Version); ok && newer {
			out["changesUrl"] = fmt.Sprintf("%s/compare/v%s...v%s", src, Version, st.LatestVersion)
		} else {
			out["changesUrl"] = src + "/commits"
		}
	}
	var last selfUpdateResult
	if s.loadJSONSetting(selfUpdateLastKey, &last) {
		out["last"] = last
	}
	return out
}

func (s *Server) handleSelfUpdateStatus(w http.ResponseWriter, r *http.Request, u *User) error {
	var st selfUpdateState
	s.loadJSONSetting(selfUpdateStateKey, &st)
	return ok(w, s.selfUpdateView(s.detectSelf(r.Context()), st))
}

func (s *Server) handleSelfUpdateCheck(w http.ResponseWriter, r *http.Request, u *User) error {
	si, st := s.checkSelfUpdate(r.Context())
	return ok(w, s.selfUpdateView(si, st))
}

// selfUpdateAvailable is the cheap check used for the sidebar badge: it only
// reads the stored result and asks the local Docker daemon.
func (s *Server) selfUpdateAvailable(ctx context.Context) bool {
	var st selfUpdateState
	if !s.loadJSONSetting(selfUpdateStateKey, &st) {
		return false
	}
	if st.RemoteDigest == "" && !releaseNewer(Version, st.LatestVersion) {
		return false
	}
	return s.selfUpdateView(s.detectSelf(ctx), st)["updateAvailable"] == true
}

// ---------- upgrading ----------

// updaterScript runs inside the helper container (the new panel image, which
// ships docker-compose). Values come in through the environment so that no
// path ever has to be quoted for the shell.
const updaterScript = `set -eu
set -f
sleep 3
set --
IFS='
'
for f in $PU_FILES; do set -- "$@" -f "$f"; done
for f in ${PU_ENV_FILES:-}; do if [ -f "$f" ]; then set -- "$@" --env-file "$f"; fi; done
unset IFS
echo "==> docker compose -p $PU_PROJECT up -d --no-deps $PU_SERVICE"
docker-compose -p "$PU_PROJECT" --project-directory "$PU_DIR" "$@" up -d --no-deps --pull never "$PU_SERVICE"
echo "==> 完成"
`

func helperBinds(si *selfInfo) []string {
	binds := []string{si.DockerSock + ":/var/run/docker.sock"}
	seen := map[string]bool{}
	add := func(dir string) {
		dir = path.Clean(dir)
		if dir == "/" || dir == "." || seen[dir] {
			return
		}
		seen[dir] = true
		binds = append(binds, dir+":"+dir+":ro")
	}
	add(si.WorkingDir)
	for _, f := range append(append([]string{}, si.ConfigFiles...), si.EnvFiles...) {
		if path.IsAbs(f) {
			add(path.Dir(f))
		}
	}
	return binds
}

func (s *Server) handleSelfUpdate(w http.ResponseWriter, r *http.Request, u *User) error {
	si := s.detectSelf(r.Context())
	if !si.Supported {
		return bad("%s", si.Reason)
	}
	if s.setting(selfUpdatePendingKey, "") != "" || s.jobs.HasLiveKind("panel.update") {
		return errStatus(http.StatusConflict, "面板升级正在进行中")
	}
	if active := s.jobs.LiveTitles(""); len(active) > 0 {
		return errStatus(http.StatusConflict, "当前有正在执行的后台任务（%s），升级会重启面板并中断它们，请等待完成或取消后再升级", strings.Join(active, "、"))
	}
	actor := u.Username
	jobID := s.jobs.Submit(jobSpec("panel.update", "升级面板", si.ImageRef, actor, "panel:update"), func(run *jobRun) error {
		return s.runSelfUpdate(run, si, actor)
	})
	if jobID == "" {
		return errStatus(http.StatusConflict, "面板正在恢复或升级，暂不接受新任务")
	}
	s.audit(r, u, "panel.update", si.ImageRef, "从 v"+Version+" 升级", nil)
	return ok(w, map[string]any{"jobId": jobID, "bootId": s.bootID})
}

func (s *Server) runSelfUpdate(run *jobRun, si *selfInfo, actor string) error {
	ctx := run.Context()
	run.Logf("==> 当前版本 v%s，镜像 %s", Version, si.ImageRef)
	run.Logf("==> 拉取镜像 %s", si.ImageRef)
	run.SetProgress(10)
	if err := s.dk.PullImageAuth(ctx, si.ImageRef, s.registryAuth(registryHost(si.ImageRef))); err != nil {
		return fmt.Errorf("拉取镜像失败：%w", err)
	}
	img, err := s.dk.InspectImage(ctx, si.ImageRef)
	if err != nil {
		return fmt.Errorf("读取新镜像失败：%w", err)
	}
	run.SetProgress(70)
	if img.Id == si.ImageID {
		run.Logf("✓ 已经是最新镜像，无需升级")
		var st selfUpdateState
		if s.loadJSONSetting(selfUpdateStateKey, &st) && st.Image == si.ImageRef && len(img.RepoDigests) > 0 {
			_, st.RemoteDigest, _ = strings.Cut(img.RepoDigests[0], "@")
			s.saveJSONSetting(selfUpdateStateKey, st)
		}
		return nil
	}
	toVersion := img.Config.Labels["org.opencontainers.image.version"]
	if _, ok := parseRelease(toVersion); !ok {
		toVersion = ""
	}
	if toVersion != "" {
		run.Logf("新镜像版本：v%s", toVersion)
	}

	if active, ok := s.jobs.TryFreezeExcept(run.ID); !ok {
		return fmt.Errorf("有后台任务正在执行（%s），已取消升级；新镜像已拉取，稍后重试即可", strings.Join(active, "、"))
	}
	unfreeze := true
	defer func() {
		if unfreeze {
			s.jobs.Unfreeze()
		}
	}()

	helperName := si.ContainerName + "-updater"
	if old, err := s.dk.InspectContainer(ctx, helperName); err == nil {
		if old.State.Running {
			return fmt.Errorf("升级助手容器 %s 仍在运行，请稍后再试", helperName)
		}
		_ = s.dk.RemoveContainer(ctx, old.Id, true)
	}

	pending := selfUpdatePending{
		JobID: run.ID, HelperName: helperName, FromVersion: Version, FromImage: si.ImageID,
		ToImage: img.Id, ToVersion: toVersion, Actor: actor, StartedAt: time.Now().Unix(),
	}
	s.saveJSONSetting(selfUpdatePendingKey, pending)

	run.Logf("==> 启动升级助手容器 %s", helperName)
	id, err := s.dk.StartDetached(ctx, docker.RunOptions{
		Name:       helperName,
		Image:      img.Id,
		Entrypoint: []string{"/bin/sh", "-c", updaterScript},
		Cmd:        []string{},
		Env: []string{
			"PU_PROJECT=" + si.Project,
			"PU_SERVICE=" + si.Service,
			"PU_DIR=" + si.WorkingDir,
			"PU_FILES=" + strings.Join(si.ConfigFiles, "\n"),
			"PU_ENV_FILES=" + strings.Join(si.EnvFiles, "\n"),
		},
		Labels: map[string]string{updaterLabel: "1", "panel.monitor": "false"},
		Binds:  helperBinds(si),
	})
	if err != nil {
		s.setSetting(selfUpdatePendingKey, "")
		return fmt.Errorf("启动升级助手失败：%w", err)
	}
	pending.HelperID = id
	s.saveJSONSetting(selfUpdatePendingKey, pending)
	unfreeze = false
	run.SetProgress(100)
	run.Logf("✓ 升级助手已启动，面板将在几秒后重启为新版本")
	s.goBackground(func(ctx context.Context) { s.watchUpdater(ctx, id, true) })
	return nil
}

// watchUpdater waits for the helper container to exit and records the
// outcome. inOldPanel is true in the process that started the helper: if
// the helper exits while that process is still alive, the panel was not
// replaced, so job submissions are re-enabled.
func (s *Server) watchUpdater(ctx context.Context, helperID string, inOldPanel bool) {
	var c *docker.ContainerJSON
	deadline := time.Now().Add(10 * time.Minute)
	for {
		var err error
		c, err = s.dk.InspectContainer(ctx, helperID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if docker.IsNotFound(err) {
				break
			}
		} else if !c.State.Running && c.State.Status != "created" {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
	var pending selfUpdatePending
	if !s.loadJSONSetting(selfUpdatePendingKey, &pending) || (pending.HelperID != "" && pending.HelperID != helperID) {
		return
	}
	res := selfUpdateResult{FromVersion: pending.FromVersion, ToVersion: Version, Actor: pending.Actor, StartedAt: pending.StartedAt, FinishedAt: time.Now().Unix()}
	if c != nil {
		res.Log = s.helperLog(ctx, helperID)
	}
	self := s.detectSelf(ctx)
	switch {
	case c == nil:
		res.Error = "升级助手容器已不存在，无法确认升级结果"
	case c.State.Running:
		res.Error = "升级助手运行超时"
	case c.State.ExitCode != 0:
		res.Error = fmt.Sprintf("升级助手退出码 %d", c.State.ExitCode)
		if lines := strings.Split(strings.TrimSpace(res.Log), "\n"); lines[len(lines)-1] != "" {
			res.Error += "：" + lines[len(lines)-1]
		}
	}
	switch {
	case self.ImageID != "" && self.ImageID == pending.ToImage:
		res.OK = res.Error == ""
		if res.Error != "" {
			res.Error = "面板已运行新镜像，但" + res.Error
		}
	case res.Error == "":
		res.Error = "升级助手已结束，但面板仍在运行旧镜像"
	}
	if !res.OK {
		res.ToVersion = Version
	}
	if inOldPanel && ctx.Err() != nil {
		return // being replaced right now; the new panel records the result
	}
	s.saveJSONSetting(selfUpdateLastKey, res)
	s.setSetting(selfUpdatePendingKey, "")
	if c != nil && !c.State.Running {
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = s.dk.RemoveContainer(rctx, helperID, true)
		cancel()
	}
	detail := fmt.Sprintf("v%s → v%s", res.FromVersion, res.ToVersion)
	var aerr error
	if !res.OK {
		aerr = errors.New(res.Error)
	}
	s.audit(nil, nil, "panel.update.result", self.ImageRef, detail, aerr)
	if !res.OK {
		s.notify.Emit(notify.Event{Type: "image_update", Title: "Compose Panel 升级失败", Body: res.Error, Target: "compose-panel-update", Link: "/settings#system"})
	}
	if inOldPanel {
		s.jobs.Unfreeze()
	}
}

func (s *Server) helperLog(ctx context.Context, id string) string {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rc, err := s.dk.Logs(lctx, id, "200", false, false, 0)
	if err != nil {
		return ""
	}
	defer rc.Close()
	var lines []string
	sc := bufio.NewScanner(io.LimitReader(rc, 256<<10)) // Logs already demultiplexes
	for sc.Scan() {
		lines = append(lines, strings.TrimRight(sc.Text(), "\r"))
	}
	return strings.Join(lines, "\n")
}

// reconcileSelfUpdate runs at startup: if an upgrade was handed to the
// helper before the restart, wait for the helper and record the outcome.
func (s *Server) reconcileSelfUpdate(ctx context.Context) {
	var pending selfUpdatePending
	if !s.loadJSONSetting(selfUpdatePendingKey, &pending) {
		return
	}
	id := pending.HelperID
	if id == "" {
		id = pending.HelperName
	}
	if id == "" {
		s.setSetting(selfUpdatePendingKey, "")
		return
	}
	s.watchUpdater(ctx, id, false)
}

// selfUpdateStartup records the outcome of an upgrade that restarted the
// panel, then runs a first update check if the stored one is stale.
func (s *Server) selfUpdateStartup(ctx context.Context) {
	s.reconcileSelfUpdate(ctx)
	var st selfUpdateState
	s.loadJSONSetting(selfUpdateStateKey, &st)
	if s.setting("panel_update_cron", "") == "" || time.Since(time.Unix(st.CheckedAt, 0)) < 12*time.Hour {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}
	s.scheduledSelfUpdateCheck()
}
