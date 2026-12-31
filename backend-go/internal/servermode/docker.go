package servermode

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

func dockerRequest(ctx context.Context, method, path string, timeout time.Duration) ([]byte, int, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	host := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	transport := &http.Transport{}
	base := ""
	if strings.HasPrefix(host, "unix://") {
		socket := strings.TrimPrefix(host, "unix://")
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "unix", socket)
		}
		base = "http://docker"
	} else if host == "" {
		socket := "/var/run/docker.sock"
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "unix", socket)
		}
		base = "http://docker"
	} else {
		host = strings.TrimPrefix(host, "tcp://")
		if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
			host = "http://" + host
		}
		base = strings.TrimRight(host, "/")
	}
	client := &http.Client{Transport: transport, Timeout: timeout}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("Docker API: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}
func dockerJSON(ctx context.Context, path string, timeout time.Duration, target any) error {
	body, status, err := dockerRequest(ctx, http.MethodGet, path, timeout)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Docker API %d: %s", status, truncateText(string(body), 300))
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("invalid Docker API response: %w", err)
	}
	return nil
}
func truncateText(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

type dockerContainer struct {
	ID     string   `json:"Id"`
	Names  []string `json:"Names"`
	Image  string   `json:"Image"`
	State  string   `json:"State"`
	Status string   `json:"Status"`
	Ports  []struct {
		IP          string `json:"IP"`
		PrivatePort int    `json:"PrivatePort"`
		PublicPort  int    `json:"PublicPort"`
		Type        string `json:"Type"`
	} `json:"Ports"`
	Labels map[string]string `json:"Labels"`
}
type dockerInspectData struct {
	RestartCount int    `json:"RestartCount"`
	Created      string `json:"Created"`
	Name         string `json:"Name"`
	Config       struct {
		Image      string            `json:"Image"`
		Cmd        []string          `json:"Cmd"`
		Entrypoint []string          `json:"Entrypoint"`
		Env        []string          `json:"Env"`
		WorkingDir string            `json:"WorkingDir"`
		Tty        bool              `json:"Tty"`
		Labels     map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Status     string `json:"Status"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		ExitCode   int    `json:"ExitCode"`
		Error      string `json:"Error"`
		Health     *struct {
			Status        string `json:"Status"`
			FailingStreak int    `json:"FailingStreak"`
			Log           []struct {
				Output string `json:"Output"`
			} `json:"Log"`
		} `json:"Health"`
	} `json:"State"`
	HostConfig struct {
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}
type dockerStatsData struct {
	CPUStats struct {
		CPUUsage struct {
			Total  uint64   `json:"total_usage"`
			PerCPU []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		System uint64 `json:"system_cpu_usage"`
		Online int    `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		System uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

func dockerServiceStatus(c dockerContainer) string {
	switch c.State {
	case "running":
		if strings.Contains(c.Status, "(unhealthy)") {
			return "failed"
		}
		return "running"
	case "restarting":
		return "restarting"
	case "dead":
		return "failed"
	case "exited":
		if strings.Contains(c.Status, "Exited (") && !strings.Contains(c.Status, "Exited (0)") {
			return "failed"
		}
		return "stopped"
	case "created", "paused":
		return "stopped"
	default:
		return "unknown"
	}
}
func dockerServices(ctx context.Context) ([]service, error) {
	containers := []dockerContainer{}
	if err := dockerJSON(ctx, "/containers/json?all=1", 8*time.Second, &containers); err != nil {
		return nil, err
	}
	out := make([]service, 0, len(containers))
	for _, c := range containers {
		name := shortID(c.ID)
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		ports := []port{}
		seen := map[string]bool{}
		for _, p := range c.Ports {
			if p.PublicPort <= 0 {
				continue
			}
			key := strconv.Itoa(p.PublicPort) + "/" + p.Type
			if seen[key] {
				continue
			}
			seen[key] = true
			proto := p.Type
			if proto != "udp" {
				proto = "tcp"
			}
			ports = append(ports, port{Port: p.PublicPort, TargetPort: p.PrivatePort, Protocol: proto, Address: p.IP})
		}
		item := service{ID: "docker:" + shortID(c.ID), Source: "docker", Name: name, Description: c.Image, Status: dockerServiceStatus(c), State: c.Status, Group: c.Labels["com.docker.compose.project"], Ports: ports, HasLogs: true}
		out = append(out, item)
	}
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range out {
		if out[i].Status != "running" {
			continue
		}
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			id := strings.TrimPrefix(out[index].ID, "docker:")
			var stats dockerStatsData
			if err := dockerJSON(ctx, "/containers/"+id+"/stats?stream=false&one-shot=true", 6*time.Second, &stats); err == nil {
				cpuDelta := stats.CPUStats.CPUUsage.Total - stats.PreCPUStats.CPUUsage.Total
				systemDelta := stats.CPUStats.System - stats.PreCPUStats.System
				cpus := stats.CPUStats.Online
				if cpus == 0 {
					cpus = len(stats.CPUStats.CPUUsage.PerCPU)
				}
				if systemDelta > 0 && cpus > 0 {
					out[index].CPUPercent = float64(cpuDelta) / float64(systemDelta) * float64(cpus) * 100
				}
				cache := stats.MemoryStats.Stats["inactive_file"]
				if cache == 0 {
					cache = stats.MemoryStats.Stats["total_inactive_file"]
				}
				if stats.MemoryStats.Usage > cache {
					out[index].MemoryBytes = stats.MemoryStats.Usage - cache
				}
			}
			var inspect dockerInspectData
			if err := dockerJSON(ctx, "/containers/"+id+"/json", 6*time.Second, &inspect); err == nil {
				out[index].Restarts = inspect.RestartCount
				if inspect.State.StartedAt != "" && !strings.HasPrefix(inspect.State.StartedAt, "0001") {
					out[index].StartedAt = inspect.State.StartedAt
				}
			}
		}(i)
	}
	wg.Wait()
	return out, nil
}
func dockerDetail(ctx context.Context, id string) (any, error) {
	if len(id) != 12 {
		return nil, fmt.Errorf("ID container tidak valid")
	}
	var info dockerInspectData
	if err := dockerJSON(ctx, "/containers/"+id+"/json", 8*time.Second, &info); err != nil {
		return nil, err
	}
	command := strings.Join(append(append([]string{}, info.Config.Entrypoint...), info.Config.Cmd...), " ")
	envKeys := []string{}
	for _, entry := range info.Config.Env {
		key, _, _ := strings.Cut(entry, "=")
		envKeys = append(envKeys, key)
	}
	networks := []map[string]any{}
	for name, n := range info.NetworkSettings.Networks {
		item := map[string]any{"name": name}
		if n.IPAddress != "" {
			item["ip"] = n.IPAddress
		}
		networks = append(networks, item)
	}
	mounts := []map[string]any{}
	for _, m := range info.Mounts {
		mounts = append(mounts, map[string]any{"type": m.Type, "source": m.Source, "target": m.Destination, "readOnly": !m.RW})
	}
	var health any
	if info.State.Health != nil {
		last := ""
		if len(info.State.Health.Log) > 0 {
			last = truncateText(strings.TrimSpace(info.State.Health.Log[len(info.State.Health.Log)-1].Output), 500)
		}
		health = map[string]any{"status": info.State.Health.Status, "failingStreak": info.State.Health.FailingStreak, "last": last}
	}
	labels := info.Config.Labels
	var compose any
	if project := labels["com.docker.compose.project"]; project != "" {
		compose = map[string]any{"project": project, "service": labels["com.docker.compose.service"], "workingDir": labels["com.docker.compose.project.working_dir"], "configFiles": labels["com.docker.compose.project.config_files"]}
	}
	return map[string]any{"containerId": id, "image": info.Config.Image, "command": command, "workingDir": info.Config.WorkingDir, "createdAt": info.Created, "startedAt": nullTime(info.State.StartedAt), "finishedAt": nullTime(info.State.FinishedAt), "exitCode": info.State.ExitCode, "error": info.State.Error, "restarts": info.RestartCount, "restartPolicy": info.HostConfig.RestartPolicy.Name, "health": health, "compose": compose, "envKeys": envKeys, "mounts": mounts, "networks": networks, "tty": info.Config.Tty}, nil
}
func nullTime(value string) any {
	if value == "" || strings.HasPrefix(value, "0001") {
		return nil
	}
	return value
}
func dockerLogs(ctx context.Context, id string, lines int, since, until string) ([]logLine, error) {
	values := url.Values{}
	values.Set("stdout", "1")
	values.Set("stderr", "1")
	values.Set("timestamps", "1")
	values.Set("tail", strconv.Itoa(lines))
	if since != "" {
		values.Set("since", since)
	}
	if until != "" {
		values.Set("until", until)
	}
	body, status, err := dockerRequest(ctx, http.MethodGet, "/containers/"+id+"/logs?"+values.Encode(), 15*time.Second)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Docker API %d: %s", status, truncateText(string(body), 300))
	}
	decoded := decodeDockerLogFrames(body)
	out := []logLine{}
	for _, frame := range decoded {
		for _, line := range strings.Split(strings.TrimRight(frame.data, "\n"), "\n") {
			if line == "" {
				continue
			}
			timestamp := ""
			text := line
			if fields := strings.Fields(line); len(fields) > 1 {
				if parsed, e := time.Parse(time.RFC3339, fields[0]); e == nil {
					timestamp = parsed.UTC().Format(time.RFC3339Nano)
					text = strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
				}
			}
			level := "info"
			lower := strings.ToLower(text)
			if strings.Contains(lower, "error") || strings.Contains(lower, "fatal") || strings.Contains(lower, "failed") {
				level = "error"
			} else if strings.Contains(lower, "warn") {
				level = "warn"
			}
			out = append(out, logLine{T: timestamp, Text: text, Stream: frame.stream, Level: level, Service: "docker:" + id})
		}
	}
	return out, nil
}

type dockerLogFrame struct{ stream, data string }

func decodeDockerLogFrames(raw []byte) []dockerLogFrame {
	out := []dockerLogFrame{}
	offset := 0
	multiplexed := len(raw) >= 8 && raw[0] <= 2 && raw[1] == 0 && raw[2] == 0 && raw[3] == 0
	if !multiplexed {
		return []dockerLogFrame{{stream: "stdout", data: string(raw)}}
	}
	for len(raw)-offset >= 8 {
		size := int(binary.BigEndian.Uint32(raw[offset+4 : offset+8]))
		if size < 0 || len(raw)-offset-8 < size {
			break
		}
		stream := "stdout"
		if raw[offset] == 2 {
			stream = "stderr"
		}
		out = append(out, dockerLogFrame{stream: stream, data: string(raw[offset+8 : offset+8+size])})
		offset += 8 + size
	}
	return out
}

type dockerDiskUsage struct {
	LayersSize int64 `json:"LayersSize"`
	Images     []struct {
		RepoTags   []string `json:"RepoTags"`
		Containers int      `json:"Containers"`
		Size       int64    `json:"Size"`
		SharedSize int64    `json:"SharedSize"`
	} `json:"Images"`
	Containers []struct {
		SizeRw     int64 `json:"SizeRw"`
		SizeRootFs int64 `json:"SizeRootFs"`
	} `json:"Containers"`
	Volumes []struct {
		UsageData *struct {
			Size     int64 `json:"Size"`
			RefCount int   `json:"RefCount"`
		} `json:"UsageData"`
	} `json:"Volumes"`
	BuildCache []struct {
		InUse  bool  `json:"InUse"`
		Shared bool  `json:"Shared"`
		Size   int64 `json:"Size"`
	} `json:"BuildCache"`
}

func dockerSystemDisk(ctx context.Context) (map[string]any, error) {
	var usage dockerDiskUsage
	if err := dockerJSON(ctx, "/system/df", 20*time.Second, &usage); err != nil {
		return nil, err
	}
	images := map[string]uint64{"count": 0, "bytes": 0, "reclaimableBytes": 0}
	for _, image := range usage.Images {
		images["count"]++
		if image.Size > 0 {
			images["bytes"] += uint64(image.Size)
		}
		if image.Containers <= 0 && (len(image.RepoTags) == 0 || (len(image.RepoTags) == 1 && image.RepoTags[0] == "<none>:<none>")) {
			reclaim := image.Size - image.SharedSize
			if reclaim > 0 {
				images["reclaimableBytes"] += uint64(reclaim)
			}
		}
	}
	if usage.LayersSize > 0 {
		images["bytes"] = uint64(usage.LayersSize)
	}
	containers := map[string]uint64{"count": uint64(len(usage.Containers)), "bytes": 0}
	for _, c := range usage.Containers {
		if c.SizeRw > 0 {
			containers["bytes"] += uint64(c.SizeRw)
		}
	}
	volumes := map[string]uint64{"count": uint64(len(usage.Volumes)), "bytes": 0, "unusedCount": 0}
	for _, v := range usage.Volumes {
		if v.UsageData != nil {
			if v.UsageData.Size > 0 {
				volumes["bytes"] += uint64(v.UsageData.Size)
			}
			if v.UsageData.RefCount == 0 {
				volumes["unusedCount"]++
			}
		}
	}
	cache := map[string]uint64{"count": 0, "bytes": 0, "reclaimableBytes": 0}
	for _, c := range usage.BuildCache {
		cache["count"]++
		if c.Size > 0 {
			if !c.Shared {
				cache["bytes"] += uint64(c.Size)
			}
			if !c.InUse && !c.Shared {
				cache["reclaimableBytes"] += uint64(c.Size)
			}
		}
	}
	return map[string]any{"images": images, "containers": containers, "volumes": volumes, "buildCache": cache}, nil
}
func dockerPrunePreviewAPI(ctx context.Context) (map[string]any, error) {
	var usage dockerDiskUsage
	if err := dockerJSON(ctx, "/system/df", 20*time.Second, &usage); err != nil {
		return nil, err
	}
	images, bytes := 0, uint64(0)
	for _, image := range usage.Images {
		dangling := len(image.RepoTags) == 0 || (len(image.RepoTags) == 1 && image.RepoTags[0] == "<none>:<none>")
		if dangling && image.Containers <= 0 {
			images++
			size := image.Size - image.SharedSize
			if size > 0 {
				bytes += uint64(size)
			}
		}
	}
	entries := 0
	cacheBytes := uint64(0)
	for _, item := range usage.BuildCache {
		if !item.InUse {
			entries++
			if !item.Shared && item.Size > 0 {
				cacheBytes += uint64(item.Size)
			}
		}
	}
	return map[string]any{"danglingImages": images, "danglingImageBytes": bytes, "buildCacheEntries": entries, "buildCacheBytes": cacheBytes}, nil
}
func dockerPruneAPI(ctx context.Context) (string, error) {
	filters := url.QueryEscape(`{"dangling":["true"]}`)
	images, status, err := dockerRequest(ctx, http.MethodPost, "/images/prune?filters="+filters, 2*time.Minute)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("Docker image prune API %d: %s", status, truncateText(string(images), 300))
	}
	var imageResult struct {
		ImagesDeleted  []any  `json:"ImagesDeleted"`
		SpaceReclaimed uint64 `json:"SpaceReclaimed"`
	}
	_ = json.Unmarshal(images, &imageResult)
	cache, status, err := dockerRequest(ctx, http.MethodPost, "/build/prune", 2*time.Minute)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("Docker build prune API %d: %s", status, truncateText(string(cache), 300))
	}
	var cacheResult struct {
		SpaceReclaimed uint64 `json:"SpaceReclaimed"`
	}
	_ = json.Unmarshal(cache, &cacheResult)
	return fmt.Sprintf("%d image dihapus, %.1f MB dibebaskan", len(imageResult.ImagesDeleted), float64(imageResult.SpaceReclaimed+cacheResult.SpaceReclaimed)/1048576), nil
}
func dockerAction(ctx context.Context, id, action string) (string, error) {
	if len(id) != 12 {
		return "", fmt.Errorf("ID container tidak valid")
	}
	path := ""
	switch action {
	case "start":
		path = "/containers/" + id + "/start"
	case "stop":
		path = "/containers/" + id + "/stop?t=10"
	case "restart":
		path = "/containers/" + id + "/restart?t=10"
	default:
		return "", fmt.Errorf("Aksi Docker tidak tersedia")
	}
	_, status, err := dockerRequest(ctx, http.MethodPost, path, 45*time.Second)
	if err != nil {
		return "", err
	}
	if status == 304 {
		return "Sudah dalam kondisi itu", nil
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("Docker API %d", status)
	}
	return "Selesai", nil
}
func dockerComposeRestart(ctx context.Context, project string) (string, error) {
	filters := url.QueryEscape(`{"label":["com.docker.compose.project=` + project + `"]}`)
	var containers []struct {
		ID string `json:"Id"`
	}
	if err := dockerJSON(ctx, "/containers/json?all=1&filters="+filters, 8*time.Second, &containers); err != nil {
		return "", err
	}
	if len(containers) == 0 {
		return "", fmt.Errorf("Project Compose tidak punya container")
	}
	for _, c := range containers {
		if _, err := dockerAction(ctx, c.ID[:min(12, len(c.ID))], "restart"); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%d container di-restart", len(containers)), nil
}
