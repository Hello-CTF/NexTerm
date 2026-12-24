package production

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/kube"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// newKubeTestCluster serves the discovery documents and a pod delete.
func newKubeTestCluster(t *testing.T, deletes *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cluster-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"gitVersion":"v1.35.0"}`)
		case r.URL.Path == "/apis":
			_, _ = io.WriteString(w, `{"kind":"APIGroupList","groups":[]}`)
		case r.URL.Path == "/api/v1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","kind":"Pod","namespaced":true,"verbs":["list","delete"]}]}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/default/pods/web-1":
			deletes.Add(1)
			_, _ = io.WriteString(w, `{"kind":"Status","status":"Success"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func createKubeAsset(t *testing.T, ctx context.Context, database *store.Store, credentialVault *vault.Vault, server *httptest.Server, authKind, secret, tags string) string {
	t.Helper()
	credID, err := putProductionCredential(ctx, credentialVault, database, "", "cluster", "kube_"+authKind, secret)
	if err != nil {
		t.Fatal(err)
	}
	host, portText, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "https://"))
	port, _ := strconv.Atoi(portText)
	port32 := int32(port)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	options, _ := json.Marshal(kube.Options{CAData: caPEM, Context: "ctx"})
	row, err := database.AssetCreate(ctx, store.AssetInput{
		Kind: kube.AssetKind, Name: "prod-cluster", Host: &host, Port: &port32, AuthKind: &authKind, CredID: &credID,
		OptionsJSON: string(options), Tags: tags,
	})
	if err != nil {
		t.Fatal(err)
	}
	confirmTestConnection(t, database, row.ID)
	return row.ID
}

func TestKubeDeleteOnProductionClusterNeedsTypedConfirmationAndIsAudited(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	initTestVault(t, ctx, database)
	credentialVault := vault.Load(ctx, database)
	if err := credentialVault.UnlockMaster(ctx, "test-password"); err != nil {
		t.Fatal(err)
	}
	var deletes atomic.Int32
	server := newKubeTestCluster(t, &deletes)
	assetID := createKubeAsset(t, ctx, database, credentialVault, server, kube.AuthToken, "cluster-token", "env:production")
	service := newProductionKubeService(database, credentialVault, nil, true, nil, nil)
	pods := kube.KubeResourceRef{Version: "v1", Resource: "pods"}

	err = service.Delete(ctx, assetID, pods, "default", "web-1", nil)
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		t.Fatalf("unconfirmed delete err = %v", err)
	}
	if deletes.Load() != 0 {
		t.Fatal("the pod was deleted without confirmation")
	}
	detail, ok := ipcErr.Detail.(dockerConfirmationRequiredDetail)
	if !ok || detail.Kind != kubeProductionConfirmationKind || len(detail.RequiredEnvironmentNames) != 1 || detail.ProductionTargets[0].AssetID != assetID {
		t.Fatalf("challenge detail = %#v", ipcErr.Detail)
	}
	wrong, _ := json.Marshal(dockerProductionConfirmation{Confirmed: true, TargetSetHash: detail.TargetSetHash, CommandHash: detail.CommandHash, EnvironmentNames: []string{"staging"}})
	if err := service.Delete(ctx, assetID, pods, "default", "web-1", wrong); !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		t.Fatalf("wrong environment err = %v", err)
	}
	// A confirmation binds the operation: it cannot be replayed for another object.
	confirmation, _ := json.Marshal(dockerProductionConfirmation{Confirmed: true, TargetSetHash: detail.TargetSetHash, CommandHash: detail.CommandHash, EnvironmentNames: detail.RequiredEnvironmentNames})
	if err := service.Delete(ctx, assetID, pods, "default", "web-2", confirmation); !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		t.Fatalf("replayed confirmation err = %v", err)
	}
	if err := service.Delete(ctx, assetID, pods, "default", "web-1", confirmation); err != nil {
		t.Fatal(err)
	}
	if deletes.Load() != 1 {
		t.Fatalf("deletes = %d", deletes.Load())
	}
	for _, kind := range []string{kubeProductionConfirmationKind, kube.OperationDelete} {
		kind := kind
		rows, err := database.AuditQuery(ctx, store.AuditQuery{Kind: &kind, AssetID: &assetID, Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("audit %s = %v, %v", kind, rows, err)
		}
	}
}

func TestKubeNonProductionClusterSkipsConfirmation(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	initTestVault(t, ctx, database)
	credentialVault := vault.Load(ctx, database)
	if err := credentialVault.UnlockMaster(ctx, "test-password"); err != nil {
		t.Fatal(err)
	}
	var deletes atomic.Int32
	server := newKubeTestCluster(t, &deletes)
	assetID := createKubeAsset(t, ctx, database, credentialVault, server, kube.AuthToken, "cluster-token", "env:staging")
	service := newProductionKubeService(database, credentialVault, nil, true, nil, nil)
	if err := service.Delete(ctx, assetID, kube.KubeResourceRef{Version: "v1", Resource: "pods"}, "default", "web-1", nil); err != nil {
		t.Fatal(err)
	}
	if deletes.Load() != 1 {
		t.Fatalf("deletes = %d", deletes.Load())
	}
}

func TestKubeconfigCredentialsAreDesktopOnly(t *testing.T) {
	for _, testCase := range []struct {
		desktop bool
		goos    string
		want    bool
	}{
		{true, "linux", true}, {true, "darwin", true}, {true, "windows", true},
		{true, "android", false}, {true, "ios", false}, {false, "linux", false},
	} {
		if got := kubeLocalKubeconfig(testCase.desktop, testCase.goos); got != testCase.want {
			t.Fatalf("kubeLocalKubeconfig(%t, %s) = %t", testCase.desktop, testCase.goos, got)
		}
	}
	ctx := context.Background()
	for _, goos := range []string{"android", "ios"} {
		policy := kubePolicyForGOOS(kube.Policy{Approvals: &kubeExecApprovals{}}, true, goos)
		document := func(user string) string {
			return "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: 'https://10.0.0.1:6443'}}]\n" +
				"contexts: [{name: ctx, context: {cluster: c, user: u}}]\nusers: [{name: u, user: " + user + "}]\n"
		}
		items, err := kube.ParseKubeconfig(ctx, document("{token: abc}"), policy)
		if err != nil || len(items) != 1 || items[0].Error != "" {
			t.Fatalf("%s token context = %+v, %v", goos, items, err)
		}
		items, err = kube.ParseKubeconfig(ctx, document("{exec: {apiVersion: client.authentication.k8s.io/v1, command: aws}}"), policy)
		if err != nil || len(items) != 1 || items[0].Error == "" || items[0].ExecPlugin != nil {
			t.Fatalf("%s exec context = %+v, %v", goos, items, err)
		}
		// A synced asset with a plugin is refused with the reason, not with a question to allow it.
		_, err = policy.Approvals.ExecPluginApproved(ctx, "hash")
		requireUnsupported(t, err, goos+" stored exec plugin")
		requireUnsupported(t, policy.Approvals.ApproveExecPlugin(ctx, "hash"), goos+" approval")
	}
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	initTestVault(t, ctx, database)
	credentialVault := vault.Load(ctx, database)
	if err := credentialVault.UnlockMaster(ctx, "test-password"); err != nil {
		t.Fatal(err)
	}
	var deletes atomic.Int32
	server := newKubeTestCluster(t, &deletes)
	kubeconfig := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: " + server.URL + "}}]\n" +
		"contexts: [{name: ctx, context: {cluster: c, user: u}}]\nusers: [{name: u, user: {exec: {apiVersion: client.authentication.k8s.io/v1, command: /bin/false}}}]\n"
	assetID := createKubeAsset(t, ctx, database, credentialVault, server, kube.AuthKubeconfig, kubeconfig, "")
	server2 := newProductionKubeService(database, credentialVault, nil, false, nil, nil)
	_, err = server2.Info(ctx, assetID, false)
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeUnsupported {
		t.Fatalf("server kubeconfig err = %v", err)
	}
}

func TestProbeKubeAssetGoesThroughJumpSessionOnTheDefaultPort(t *testing.T) {
	database := newDBTunnelTestStore(t)
	owner := ipc.WithUserID(t.Context(), "owner-a")
	via, err := database.AssetCreate(owner, store.AssetInput{Kind: session.KindSSH, Name: "jump", OptionsJSON: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	host := "10.9.9.10"
	row, err := database.AssetCreate(owner, store.AssetInput{Kind: kube.AssetKind, Name: "cluster", Host: &host, OptionsJSON: `{"viaAssetId":"` + via.ID + `"}`})
	if err != nil {
		t.Fatal(err)
	}
	manager, transport := connectedViaManager(t, owner, via.ID, session.KindSSH)
	service := &terminalCommandService{database: database, sessions: manager}
	target := service.resolveAssetProbeTarget(owner, row.ID)
	if target.viaAssetID != via.ID {
		t.Fatalf("viaAssetID = %q", target.viaAssetID)
	}
	if err := service.probeReachability(owner, target, time.Second); !errors.Is(err, errDBTunnelTestDial) {
		t.Fatalf("probe err = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.addresses) != 1 || transport.addresses[0] != "10.9.9.10:6443" {
		t.Fatalf("jump dial addresses = %v", transport.addresses)
	}
}

func TestKubeResolverRefusesACredentialOfAnotherKind(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	initTestVault(t, ctx, database)
	credentialVault := vault.Load(ctx, database)
	if err := credentialVault.UnlockMaster(ctx, "test-password"); err != nil {
		t.Fatal(err)
	}
	// An SSH password left on an asset whose kind was changed to a cluster.
	credID, err := putProductionCredential(ctx, credentialVault, database, "", "ssh", "password", "ssh-password")
	if err != nil {
		t.Fatal(err)
	}
	host, authKind := "10.0.0.1", "token"
	row, err := database.AssetCreate(ctx, store.AssetInput{Kind: kube.AssetKind, Name: "c", Host: &host, AuthKind: &authKind, CredID: &credID, OptionsJSON: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	_, err = kube.NewStoreResolver(database, credentialVault).ResolveKubeAsset(ctx, row.ID)
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeBadParam {
		t.Fatalf("err = %v", err)
	}
}

func TestKubeExecApprovalsStayOnThisMachine(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	approvals := &kubeExecApprovals{database: database}
	plugin := kube.NewExecPlugin("aws", []string{"eks", "get-token"}, nil)
	if ok, err := approvals.ExecPluginApproved(ctx, plugin.Hash); err != nil || ok {
		t.Fatalf("approved before approval: %t %v", ok, err)
	}
	for range 2 {
		if err := approvals.ApproveExecPlugin(ctx, plugin.Hash); err != nil {
			t.Fatal(err)
		}
	}
	reopened := &kubeExecApprovals{database: database}
	if ok, err := reopened.ExecPluginApproved(ctx, plugin.Hash); err != nil || !ok {
		t.Fatalf("approval not stored: %t %v", ok, err)
	}
	raw, _, _ := database.SettingGet(ctx, kubeExecApprovalsSettingKey)
	if raw != `["`+plugin.Hash+`"]` {
		t.Fatalf("stored = %s", raw)
	}
}

func TestPhoneConnectsWithAStoredKubeconfigUnlessItRunsAProgram(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	initTestVault(t, ctx, database)
	credentialVault := vault.Load(ctx, database)
	if err := credentialVault.UnlockMaster(ctx, "test-password"); err != nil {
		t.Fatal(err)
	}
	var deletes atomic.Int32
	server := newKubeTestCluster(t, &deletes)
	kubeconfig := func(user string) string {
		return "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {insecure-skip-tls-verify: true, server: " + server.URL + "}}]\n" +
			"contexts: [{name: ctx, context: {cluster: c, user: u}}]\nusers: [{name: u, user: " + user + "}]\n"
	}
	service := kube.NewService(kube.NewStoreResolver(database, credentialVault),
		kube.WithPolicy(kubePolicyForGOOS(kube.Policy{Approvals: &kubeExecApprovals{database: database}}, true, "ios")))
	withToken := createKubeAsset(t, ctx, database, credentialVault, server, kube.AuthKubeconfig, kubeconfig("{token: cluster-token}"), "")
	if _, err := service.Info(ctx, withToken, false); err != nil {
		t.Fatalf("token kubeconfig on a phone: %v", err)
	}
	withProgram := createKubeAsset(t, ctx, database, credentialVault, server, kube.AuthKubeconfig,
		kubeconfig("{exec: {apiVersion: client.authentication.k8s.io/v1, command: /bin/false}}"), "")
	_, err = service.Info(ctx, withProgram, false)
	requireUnsupported(t, err, "exec kubeconfig on a phone")
}
