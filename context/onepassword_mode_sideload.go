//go:build !wasm && onepassword_sideload && !onepassword_bundled

package context

import (
	gocontext "context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	extism "github.com/extism/go-sdk"
	"github.com/tetratelabs/wazero/api"
)

// OnePasswordCoreEnv names the file that holds 1Password's core. Only the
// environment sets it: a property or a connection could be another's to write.
const OnePasswordCoreEnv = "COMMONS_DB_ONEPASSWORD_CORE"

// The core gets the service account's token, so this build runs one core and no
// other: internal/wasm/core.wasm of 1Password's Go SDK at the version that go.mod
// requires. A test compares the two, so an upgrade changes both.
const (
	onePasswordCoreSHA256  = "63e47f361fd31c35fd702db07d957e8b43ab3efd9fd0d84b9b6afbc2c16cfc87"
	onePasswordCoreSize    = 13_410_917
	onePasswordCoreVersion = "0050001"
)

// onePasswordHosts is where the core may send requests.
var onePasswordHosts = []string{"*.1password.com", "*.1password.ca", "*.1password.eu"}

// onePasswordSessionsShareCore: each account has an instance of the core, so a
// slow lookup of one holds up no other.
const onePasswordSessionsShareCore = false

func loadOnePasswordCore() (onePasswordSignIn, error) {
	wasm, err := readOnePasswordCore(os.Getenv(OnePasswordCoreEnv))
	if err != nil {
		return nil, err
	}
	compiled, err := extism.NewCompiledPlugin(gocontext.Background(), extism.Manifest{
		Wasm: []extism.Wasm{extism.WasmData{Data: wasm}}, AllowedHosts: onePasswordHosts,
	}, extism.PluginConfig{}, onePasswordImports())
	if err != nil {
		return nil, fmt.Errorf("compile the 1password core: %w", err)
	}
	return func(ctx gocontext.Context, token string) (onePasswordSession, error) {
		return signInToSideloadedOnePassword(ctx, compiled, token)
	}, nil
}

// readOnePasswordCore reads path once and checks what it read, so a file that
// changes afterwards is not run.
func readOnePasswordCore(path string) ([]byte, error) {
	if path == "" {
		return nil, fmt.Errorf("this build reads 1password through a core it loads from a file: set %s to core.wasm of 1Password's Go SDK", OnePasswordCoreEnv)
	}
	file, err := os.Open(path) //nolint:gosec // the operator's own setting, checked below
	if err != nil {
		return nil, fmt.Errorf("open the 1password core: %w", err)
	}
	defer func() { _ = file.Close() }()
	wasm, err := io.ReadAll(io.LimitReader(file, onePasswordCoreSize+1))
	if err != nil {
		return nil, fmt.Errorf("read the 1password core: %w", err)
	}
	digest := sha256.Sum256(wasm)
	if got := hex.EncodeToString(digest[:]); got != onePasswordCoreSHA256 {
		return nil, fmt.Errorf("%s is not the 1password core this build was made for: its sha256 is %s, expected %s", path, got, onePasswordCoreSHA256)
	}
	return wasm, nil
}

// sideloadedOnePassword is an instance of the core of its own, so one account's
// failure leaves the others' sessions alone.
type sideloadedOnePassword struct {
	core   *extism.Plugin
	client uint64
}

func signInToSideloadedOnePassword(ctx gocontext.Context, compiled *extism.CompiledPlugin, token string) (onePasswordSession, error) {
	// The instance outlives the lookup that needed it first.
	core, err := compiled.Instance(gocontext.WithoutCancel(ctx), extism.PluginInstanceConfig{})
	if err != nil {
		return nil, fmt.Errorf("start the 1password core: %w", err)
	}
	config, err := json.Marshal(map[string]any{
		"serviceAccountToken": token, "programmingLanguage": "Go", "sdkVersion": onePasswordCoreVersion,
		"integrationName": onePasswordIntegration, "integrationVersion": onePasswordIntegrationVersion,
		"requestLibraryName": "net/http", "requestLibraryVersion": runtime.Version(),
		"os": runtime.GOOS, "osVersion": "0.0.0", "architecture": runtime.GOARCH, "account_name": nil,
	})
	if err != nil {
		return nil, errors.New("describe the 1password client")
	}
	session := &sideloadedOnePassword{core: core}
	answer, err := session.send(ctx, "init_client", config)
	if err == nil {
		err = json.Unmarshal(answer, &session.client)
	}
	if err != nil {
		_ = core.Close(gocontext.WithoutCancel(ctx))
		return nil, err
	}
	runtime.AddCleanup(session, func(core *extism.Plugin) { _ = core.Close(gocontext.Background()) }, core)
	return session, nil
}

func (s *sideloadedOnePassword) send(ctx gocontext.Context, function string, input []byte) ([]byte, error) {
	_, answer, err := s.core.CallWithContext(ctx, function, input)
	if err == nil {
		return answer, nil
	}
	var refused struct{ Name, Message string }
	if json.Unmarshal([]byte(err.Error()), &refused) == nil && refused.Message != "" {
		if refused.Name == "AuthExpired" {
			return nil, fmt.Errorf("%s: %w", refused.Message, errOnePasswordSession)
		}
		return nil, errors.New(refused.Message)
	}
	if strings.Contains(err.Error(), "wasm stack trace") {
		return nil, fmt.Errorf("%w: %w", err, errOnePasswordSession)
	}
	return nil, err
}

func (s *sideloadedOnePassword) invoke(ctx gocontext.Context, method string, parameters map[string]any, result any) error {
	input, err := json.Marshal(map[string]any{"invocation": map[string]any{
		"clientId": s.client, "parameters": map[string]any{"name": method, "parameters": parameters},
	}})
	if err != nil {
		return fmt.Errorf("describe %s to the 1password core: %w", method, err)
	}
	answer, err := s.send(ctx, "invoke", input)
	if err != nil {
		return err
	}
	if json.Unmarshal(answer, result) != nil {
		// The decoder's error can quote the answer, which can hold a secret.
		return fmt.Errorf("the 1password core gave %s an answer that cannot be read", method)
	}
	return nil
}

func (s *sideloadedOnePassword) resolve(ctx gocontext.Context, reference string) (value string, err error) {
	err = s.invoke(ctx, "SecretsResolve", map[string]any{"secret_reference": reference}, &value)
	return value, err
}

type onePasswordOverview struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func (s *sideloadedOnePassword) vaults(ctx gocontext.Context) ([]OnePasswordVault, error) {
	var listed []onePasswordOverview
	err := s.invoke(ctx, "VaultsList", map[string]any{"params": nil}, &listed)
	vaults := make([]OnePasswordVault, len(listed))
	for i, vault := range listed {
		vaults[i] = OnePasswordVault{ID: vault.ID, Name: vault.Title}
	}
	return vaults, err
}

func (s *sideloadedOnePassword) items(ctx gocontext.Context, vault string) ([]OnePasswordItem, error) {
	var listed []onePasswordOverview
	err := s.invoke(ctx, "ItemsList", map[string]any{"vault_id": vault, "filters": []any{}}, &listed)
	items := make([]OnePasswordItem, len(listed))
	for i, item := range listed {
		items[i] = OnePasswordItem{ID: item.ID, Name: item.Title}
	}
	return items, err
}

func (s *sideloadedOnePassword) item(ctx gocontext.Context, vault, item string) (record onePasswordCoreItem, err error) {
	err = s.invoke(ctx, "ItemsGet", map[string]any{"vault_id": vault, "item_id": item}, &record)
	return record, err
}

// onePasswordImports are the functions the core expects of its host, as
// 1Password's Go SDK provides them.
func onePasswordImports() []extism.HostFunction {
	random := extism.NewHostFunctionWithStack("random_fill_imported", func(_ gocontext.Context, plugin *extism.CurrentPlugin, stack []uint64) {
		bytes := make([]byte, api.DecodeU32(stack[0]))
		_, _ = rand.Read(bytes) // never fails: it ends the process instead
		at, err := plugin.WriteBytes(bytes)
		if err != nil {
			panic(fmt.Errorf("give the 1password core random bytes: %w", err))
		}
		stack[0] = at
	}, []api.ValueType{api.ValueTypeI32}, []api.ValueType{api.ValueTypeI64})
	random.SetNamespace("op-extism-core")
	imports := []extism.HostFunction{random}

	number := func(namespace, name string, value func() int64) {
		function := extism.NewHostFunctionWithStack(name, func(_ gocontext.Context, _ *extism.CurrentPlugin, stack []uint64) {
			stack[0] = uint64(value()) //nolint:gosec // the core reads it as signed again
		}, nil, []api.ValueType{api.ValueTypeI64})
		function.SetNamespace(namespace)
		imports = append(imports, function)
	}
	now := func() int64 { return time.Now().UnixMilli() }
	number("op-now", "unix_time_milliseconds_imported", now)
	number("zxcvbn", "unix_time_milliseconds_imported", now)
	number("op-time", "utc_offset_seconds", func() int64 { _, offset := time.Now().Zone(); return int64(offset) })
	return imports
}
