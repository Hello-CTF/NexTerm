package docker

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func dfTestTable(columns []string, rows ...[]string) string {
	widths := make([]int, len(columns))
	for index, column := range columns {
		widths[index] = len(column)
	}
	for _, row := range rows {
		for index, value := range row {
			widths[index] = max(widths[index], utf8.RuneCountInString(value))
		}
	}
	formatRow := func(row []string) string {
		padded := make([]string, len(row))
		for index, value := range row {
			padded[index] = fmt.Sprintf("%-*s", widths[index], value)
		}
		return strings.Join(padded, "  ") + "\n"
	}
	var output strings.Builder
	output.WriteString(formatRow(columns))
	for _, row := range rows {
		output.WriteString(formatRow(row))
	}
	return output.String()
}

func testDFOutput() string {
	var output strings.Builder
	output.WriteString("TYPE                TOTAL  ACTIVE  SIZE     RECLAIMABLE\n")
	output.WriteString("Images              2      1       1GB      300MB (30%)\n")
	output.WriteString("Containers          2      1       4kB      2kB (50%)\n")
	output.WriteString("Local Volumes       2      1       11MB     1MB (9%)\n")
	output.WriteString("Build Cache         2      0       8kB      4kB (50%)\n\n")
	output.WriteString("Images space usage:\n")
	output.WriteString(dfTestTable(
		[]string{"REPOSITORY", "TAG", "IMAGE ID", "CREATED", "SIZE", "SHARED SIZE", "UNIQUE SIZE", "CONTAINERS"},
		[]string{"<none>", "<none>", "dangling1", "2 days ago", "300MB", "0B", "300MB", "0"},
		[]string{"nginx", "latest", "used1", "3 days ago", "1GB", "100MB", "900MB", "1"},
	))
	output.WriteString("\nContainers space usage:\n")
	output.WriteString(dfTestTable(
		[]string{"CONTAINER ID", "IMAGE", "COMMAND", "LOCAL VOLUMES", "SIZE", "CREATED", "STATUS", "NAMES"},
		[]string{"running1", "nginx:latest", "\"nginx -g\"", "1", "2kB", "2 hours ago", "Up 2 hours", "web"},
		[]string{"exited1", "nginx:latest", "\"nginx -g\"", "0", "2kB", "3 hours ago", "Exited (0) 3 hours ago", "old-web"},
	))
	output.WriteString("\nLocal Volumes space usage:\n")
	output.WriteString(dfTestTable(
		[]string{"VOLUME NAME", "LINKS", "SIZE"},
		[]string{"used-volume", "1", "10MB"},
		[]string{"orphan-volume", "0", "1MB"},
	))
	output.WriteString("\nBuild cache usage:\n")
	output.WriteString(dfTestTable(
		[]string{"CACHE ID", "CACHE TYPE", "SIZE", "CREATED", "LAST USED", "USAGE", "SHARED"},
		[]string{"cache1", "regular", "4kB", "2 days ago", "1 day ago", "1", "false"},
	))
	return output.String()
}

func TestParseDockerDFSummaryAndDetails(t *testing.T) {
	usage, err := parseDockerDF(testDFOutput())
	if err != nil {
		t.Fatal(err)
	}
	if len(usage.Categories) != 4 || usage.Categories[0].ReclaimableBytes != 300_000_000 || usage.Categories[3].ReclaimableBytes != 4000 {
		t.Fatalf("unexpected categories: %+v", usage.Categories)
	}
	if len(usage.Images) != 2 || usage.Images[0].UniqueSizeBytes != 300_000_000 || usage.Images[1].Containers != 1 {
		t.Fatalf("unexpected images: %+v", usage.Images)
	}
	if len(usage.Containers) != 2 || usage.Containers[1].Name != "old-web" || usage.Containers[1].Status != "Exited (0) 3 hours ago" || usage.Containers[1].SizeBytes != 2000 {
		t.Fatalf("unexpected containers: %+v", usage.Containers)
	}
	if len(usage.Volumes) != 2 || usage.Volumes[1].Links != 0 || usage.Volumes[1].SizeBytes != 1_000_000 {
		t.Fatalf("unexpected volumes: %+v", usage.Volumes)
	}
	if len(usage.BuildCache) != 1 || usage.BuildCache[0].SizeBytes != 4000 {
		t.Fatalf("unexpected build cache: %+v", usage.BuildCache)
	}
}

func TestDiskUsageRelationsPrunePreviewAndConfirmation(t *testing.T) {
	cli := &fakeDockerCLI{handler: func(command string) CommandResult {
		switch command {
		case "docker 'system' 'df'", "docker 'system' 'df' '-v'":
			return CommandResult{Stdout: testDFOutput()}
		case "docker 'ps' '-a' '--format' '{{json .}}'":
			return CommandResult{Stdout: "{\"ID\":\"running1\",\"Names\":\"web\",\"Mounts\":\"used-volume,/srv/bind\",\"Networks\":\"bridge,app-net\"}\n{\"ID\":\"exited1\",\"Names\":\"old-web\",\"Mounts\":\"\",\"Networks\":\"app-net\"}\n"}
		case "docker 'volume' 'ls' '--format' '{{json .}}'":
			return CommandResult{Stdout: "{\"Name\":\"used-volume\",\"Driver\":\"local\"}\n{\"Name\":\"orphan-volume\",\"Driver\":\"local\"}\n"}
		case "docker 'network' 'ls' '--format' '{{json .}}'":
			return CommandResult{Stdout: "{\"ID\":\"n1\",\"Name\":\"bridge\",\"Driver\":\"bridge\",\"Scope\":\"local\"}\n{\"ID\":\"n2\",\"Name\":\"app-net\",\"Driver\":\"bridge\",\"Scope\":\"local\"}\n{\"ID\":\"n3\",\"Name\":\"unused-net\",\"Driver\":\"bridge\",\"Scope\":\"local\"}\n"}
		case "docker 'buildx' 'du' '--format' '{{json .}}'":
			return CommandResult{Stdout: "{\"ID\":\"cache1\",\"Description\":\"cached layer\",\"Reclaimable\":true,\"Size\":\"4.096kB\"}\n{\"ID\":\"cache2\",\"Reclaimable\":false,\"Size\":9000}\n"}
		default:
			return CommandResult{Stdout: "removed\n"}
		}
	}}
	service := NewService(&stubProvider{sdkErr: ErrNoBackend, command: NewCommandBackend(cli, nil, ShellPOSIX)})
	usage, err := service.DiskUsage(t.Context(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(usage.Volumes[0].Containers) != 0 || len(usage.Volumes[1].Containers) != 1 || usage.Volumes[1].Containers[0].Name != "web" {
		t.Fatalf("volume relations = %+v", usage.Volumes)
	}
	if len(usage.Networks) != 3 || len(usage.Networks[0].Containers) != 2 || len(usage.Networks[1].Containers) != 1 || len(usage.Networks[2].Containers) != 0 {
		t.Fatalf("network relations = %+v", usage.Networks)
	}
	preview, err := service.PreviewPrune(t.Context(), "s1", []PruneKind{PruneKindContainers, PruneKindImages, PruneKindVolumes, PruneKindNetworks, PruneKindBuildCache})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Items) != 5 || preview.TotalBytes != 301_006_096 {
		t.Fatalf("preview = %+v", preview)
	}
	for _, item := range preview.Items {
		if item.ID == "running1" || item.ID == "used1" || item.ID == "used-volume" || item.ID == "app-net" || item.ID == "bridge" || item.ID == "cache2" {
			t.Fatalf("active resource included in prune preview: %+v", item)
		}
	}
	before := len(cli.all())
	if _, err := service.Prune(t.Context(), PruneRequest{SessionID: "s1", Token: preview.Token, Digest: "wrong"}); err == nil {
		t.Fatal("wrong preview digest was accepted")
	}
	if len(cli.all()) != before {
		t.Fatal("unconfirmed prune executed commands")
	}
	result, err := service.Prune(t.Context(), PruneRequest{SessionID: "s1", Token: preview.Token, Digest: preview.Digest})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 5 || result.FreedBytes != preview.TotalBytes {
		t.Fatalf("prune result = %+v", result)
	}
	commands := cli.all()
	for _, want := range []string{
		"docker 'buildx' 'prune' '--force' '--filter' 'id=cache1'",
		"docker 'container' 'rm' 'exited1'",
		"docker 'image' 'rm' 'dangling1'",
		"docker 'network' 'rm' 'unused-net'",
		"docker 'volume' 'rm' 'orphan-volume'",
	} {
		found := false
		for _, command := range commands {
			found = found || command == want
		}
		if !found {
			t.Errorf("missing command %q in %q", want, commands)
		}
	}
	if _, err := service.Prune(t.Context(), PruneRequest{SessionID: "s1", Token: preview.Token, Digest: preview.Digest}); err == nil {
		t.Fatal("used preview token was accepted twice")
	}
}

func TestReclaimableProbeUsesFixedReadOnlyCommand(t *testing.T) {
	cli := &fakeDockerCLI{results: map[string]CommandResult{"docker 'system' 'df'": {Stdout: testDFOutput()}}}
	service := NewService(&stubProvider{sdkErr: ErrNoBackend, command: NewCommandBackend(cli, nil, ShellPOSIX)})
	probe, err := service.Reclaimable(t.Context(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if probe.TotalBytes != 301_006_000 || len(probe.Categories) != 4 {
		t.Fatalf("probe = %+v", probe)
	}
	commands := cli.all()
	if len(commands) != 1 || commands[0] != "docker 'system' 'df'" {
		t.Fatalf("probe commands = %q", commands)
	}
}

func TestPruneCommandQuotesBuildCacheID(t *testing.T) {
	cli := &fakeDockerCLI{}
	backend := NewCommandBackend(cli, nil, ShellPOSIX)
	id := "cache';printf injected;#"
	if _, err := backend.RemovePruneItem(t.Context(), PruneItem{Kind: PruneKindBuildCache, ID: id}); err != nil {
		t.Fatal(err)
	}
	want := "docker 'buildx' 'prune' '--force' '--filter' " + quoteShell("id="+id, ShellPOSIX)
	if got := cli.all()[0]; got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

const (
	dfJSONCommand  = "docker 'system' 'df' '-v' '--format' '{{json .}}'"
	dfTableCommand = "docker 'system' 'df' '-v'"
)

// dfJSON has the form Docker 29.1.3 prints: every value is text, and IDs, names and mounts are not shortened.
const dfJSON = `{"Images":[{"Containers":"1","CreatedSince":"3 days ago","ID":"sha256:0123456789abcdef0123456789abcdef","Repository":"nginx","SharedSize":"100MB","Size":"1GB","Tag":"latest","UniqueSize":"900MB"},` +
	`{"Containers":"0","ID":"sha256:fedcba9876543210fedcba9876543210","Repository":"<none>","SharedSize":"N/A","Size":"300MB","Tag":"<none>","UniqueSize":"N/A"}],` +
	`"Containers":[{"Command":"\"echo 你好世界你好世界你好世界\"","ID":"aaaaaaaaaaaabbbbbbbbbbbb","Image":"nginx:latest@sha256:0123","Labels":"说明=数据库","LocalVolumes":"1","Mounts":"project_postgres_data_volume","Names":"proxy/db,数据库","Networks":"app-net","Size":"12.5MB","State":"running","Status":"Up 2 hours"},` +
	`{"Command":"\"true\"","ID":"ccccccccccccdddddddddddd","Image":"sha256:fedcba9876543210fedcba9876543210","Mounts":"","Names":"old","Networks":"app-net","Size":"0B","State":"exited","Status":"Exited (0) 3 hours ago"}],` +
	`"Volumes":[{"Driver":"local","Links":"1","Name":"project_postgres_data_volume","Size":"10MB"},{"Driver":"local","Links":"0","Name":"unread","Size":"-1B"}],` +
	`"BuildCache":[{"CacheType":"regular","ID":"cache1","InUse":"false","Shared":"true","Size":"4.1kB"}]}`

func diskTestBackend(verbose func(command string) CommandResult) (*CommandBackend, *fakeDockerCLI) {
	cli := &fakeDockerCLI{handler: func(command string) CommandResult {
		switch command {
		case "docker 'system' 'df'":
			summary, _, _ := strings.Cut(testDFOutput(), "\n\n")
			return CommandResult{Stdout: summary}
		case dfJSONCommand, dfTableCommand:
			return verbose(command)
		case "docker 'ps' '-a' '--format' '{{json .}}'":
			return CommandResult{Stdout: `{"ID":"running1","Names":"数据库","Mounts":"used-volume","Networks":"app-net"}`}
		case "docker 'volume' 'ls' '--format' '{{json .}}'":
			return CommandResult{Stdout: `{"Name":"nfs-share","Driver":"local"}`}
		case "docker 'network' 'ls' '--format' '{{json .}}'":
			return CommandResult{Stdout: `{"ID":"n2","Name":"app-net","Driver":"bridge","Scope":"local"}`}
		default:
			return commandFailure(1, "unexpected command "+command)
		}
	}}
	return NewCommandBackend(cli, nil, ShellPOSIX), cli
}

func TestDiskUsageReadsTheJSONOfTheCLI(t *testing.T) {
	backend, cli := diskTestBackend(func(string) CommandResult { return CommandResult{Stdout: dfJSON + "\n"} })
	usage, err := backend.DiskUsage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(usage.Categories) != 4 || usage.Categories[0].ReclaimableBytes != 300_000_000 {
		t.Fatalf("categories = %+v", usage.Categories)
	}
	wantImages := []DiskImage{
		{ID: "0123456789ab", Repository: "nginx", Tag: "latest", Containers: 1, SizeBytes: 1_000_000_000, UniqueSizeBytes: 900_000_000},
		{ID: "fedcba987654", Repository: "<none>", Tag: "<none>", SizeBytes: 300_000_000},
	}
	if !slices.Equal(usage.Images, wantImages) {
		t.Fatalf("images = %+v", usage.Images)
	}
	wantContainers := []DiskContainer{
		{ID: "aaaaaaaaaaaa", Name: "数据库", Image: "nginx:latest", Status: "Up 2 hours", SizeBytes: 12_500_000},
		{ID: "cccccccccccc", Name: "old", Image: "fedcba987654", Status: "Exited (0) 3 hours ago"},
	}
	if !slices.Equal(usage.Containers, wantContainers) {
		t.Fatalf("containers = %+v", usage.Containers)
	}
	if len(usage.Volumes) != 3 || usage.Volumes[0].Name != "nfs-share" || usage.Volumes[2].SizeBytes != 0 {
		t.Fatalf("volumes = %+v", usage.Volumes)
	}
	if volume := usage.Volumes[1]; volume.Links != 1 || volume.SizeBytes != 10_000_000 || len(volume.Containers) != 1 || volume.Containers[0] != (ContainerUse{ID: "aaaaaaaaaaaa", Name: "数据库"}) {
		t.Fatalf("volume = %+v", volume)
	}
	if len(usage.Networks) != 1 || len(usage.Networks[0].Containers) != 2 {
		t.Fatalf("networks = %+v", usage.Networks)
	}
	if want := []BuildCacheUsage{{ID: "cache1", Type: "regular", SizeBytes: 4100, Shared: true}}; !slices.Equal(usage.BuildCache, want) {
		t.Fatalf("build cache = %+v", usage.BuildCache)
	}
	if cli.count(dfTableCommand) != 1 || cli.count("docker 'ps'") != 0 {
		t.Fatalf("commands = %q; the JSON holds everything the table and ps give", cli.all())
	}
}

func TestDiskUsageReadsTheTableWithoutJSON(t *testing.T) {
	table := "Images space usage:\n\n" +
		dfTestTable([]string{"REPOSITORY", "TAG", "IMAGE ID", "CREATED", "SIZE", "SHARED SIZE", "UNIQUE SIZE", "CONTAINERS"}) +
		"\nContainers space usage:\n\n" +
		dfTestTable(
			[]string{"CONTAINER ID", "IMAGE", "COMMAND", "LOCAL VOLUMES", "SIZE", "CREATED", "STATUS", "NAMES"},
			[]string{"running1", "nginx:latest", "echo 你好世界你好世界你好世界", "1", "12.5MB", "2 hours", "running", "数据库"},
			[]string{"exited1", "nginx:latest", "true", "0", "2kB", "3 hours", "exited", "old"},
		) +
		"\nLocal Volumes space usage:\n\n" +
		dfTestTable([]string{"VOLUME NAME", "LINKS", "SIZE"}, []string{"used-volume", "1", "10MB"})
	for name, answer := range map[string]CommandResult{
		"Docker before 18.09": commandFailure(1, "the verbose and the format options conflict"),
		"Podman":              commandFailure(125, "Error: cannot combine --format and --verbose flags"),
		"Podman 3":            {Stdout: table},
		"output limit":        {Stdout: dfJSON[:200], Truncated: true},
	} {
		t.Run(name, func(t *testing.T) {
			backend, cli := diskTestBackend(func(command string) CommandResult {
				if command == dfJSONCommand {
					return answer
				}
				return CommandResult{Stdout: table}
			})
			usage, err := backend.DiskUsage(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			want := []DiskContainer{
				{ID: "running1", Name: "数据库", Image: "nginx:latest", Status: "running", SizeBytes: 12_500_000},
				{ID: "exited1", Name: "old", Image: "nginx:latest", Status: "exited", SizeBytes: 2000},
			}
			if !slices.Equal(usage.Containers, want) {
				t.Fatalf("containers = %+v", usage.Containers)
			}
			if verbose := cli.count(dfTableCommand); name == "Podman 3" && verbose != 1 {
				t.Fatalf("the disk usage was measured %d times", verbose)
			}
			if volume := usage.Volumes[1]; volume.Name != "used-volume" || len(volume.Containers) != 1 || volume.Containers[0].Name != "数据库" {
				t.Fatalf("volumes = %+v", usage.Volumes)
			}
		})
	}
}
