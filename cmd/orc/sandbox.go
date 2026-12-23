package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/urfave/cli/v2"

	"orc/internal/core"
	"orc/internal/plugin"
	"orc/internal/sandbox/firecracker"
	"orc/internal/sandbox/firecracker/artifact"
	"orc/internal/sandbox/host"
	"orc/internal/script"
	grpctransport "orc/internal/transport/grpc"
	"orc/internal/worker"
)

// sandboxConfig is worker.yaml's sandbox section: where sandboxed work runs
// and which proxies it reaches.
type sandboxConfig struct {
	// Driver is host (a process of the worker's user; the default) or
	// firecracker (a microVM).
	Driver string `yaml:"driver" doc:"host (a process of the worker user, no isolation) or firecracker (a microVM). Default host."`
	// MaxRunning bounds the sandboxes awake at once (default the size of the heavy pool); jobs
	// beyond it wait.
	MaxRunning int `yaml:"max_running" doc:"Sandboxes awake at once (firecracker driver). A job that needs a sleeping sandbox waits in a FIFO queue until one sleeps or its workflow run is released. Default the size of the heavy concurrency pool, also for 0."`
	// SleepAfter is how long a sandbox stays awake after its last job
	// (default 5m); then it sleeps.
	SleepAfter time.Duration `yaml:"sleep_after" doc:"How long a sandbox stays awake after its last job, a Go duration; then it sleeps and keeps its workspace. A job of its workflow run wakes it. Default 5m."`
	// PluginSetupTimeout bounds the commands of one plugin's plugin setup per
	// grant (default 2m).
	PluginSetupTimeout time.Duration `yaml:"plugin_setup_timeout" doc:"How long the commands of one plugin's plugin setup may run together at each grant, a Go duration; a longer one fails the job. Must not be negative. Default 2m."`
	// SleepMode is stop (default; the VM stops, the disk stays) or hibernate
	// (the memory and the processes stay too); firecracker driver only.
	SleepMode string `yaml:"sleep_mode" doc:"stop or hibernate (firecracker driver; the host driver warns when it is set). stop stops the VM and keeps the disk, so processes are lost. hibernate also keeps a memory snapshot, so processes survive the sleep; the snapshot takes the memory of the VM in disk space and is deleted on wake. Default stop."`
	// MinFreeDisk is the free disk space (such as 5GiB) that creating a VM,
	// waking one and writing a snapshot must leave; empty: the smaller of a
	// tenth of the partition and 5 GiB. Firecracker driver only.
	MinFreeDisk string `yaml:"min_free_disk" doc:"Free disk space (a size such as 5GiB) that creating a VM, waking one and writing a hibernate snapshot must leave (firecracker driver; the host driver warns when it is set). A creation or wake that would leave less is declined: its job stays queued and retries every 30s, and the job shows the reason. A hibernate that would leave less is a stop instead. A stop is never declined. Default the smaller of a tenth of the partition and 5GiB."`
	// Proxies are the gateways in every sandbox, each to the CP proxy of the
	// same name.
	Proxies []sandboxProxyConfig `yaml:"proxies" doc:"The control plane proxies a sandbox may call, each an entry with name, hosts, env, port and token; needs sandbox.driver firecracker, because the host driver decrypts nothing. The same name twice, a host claimed by two proxies, or a variable set by two entries is an error. Default none."`
	// BlockedCIDRs are the address ranges a sandbox must not reach; nil is
	// the default (defaultBlockedCIDRs), an empty list only the always
	// refused loopback and unspecified addresses.
	BlockedCIDRs []string          `yaml:"blocked_cidrs" doc:"CIDRs the sandbox must not reach through the worker's dials, and, for IPv4 entries, through the NAT of the firecracker driver. Loopback and unspecified addresses (127.0.0.1, 0.0.0.0, ::, ::ffff:127.0.0.1) are always refused, also with []. An invalid entry is a start-up error. Default loopback, private ranges (10/8, 172.16/12, 192.168/16, 100.64/10, fc00::/7) and link-local (169.254/16, fe80::/10), IPv4 and IPv6."`
	Firecracker  firecrackerConfig `yaml:"firecracker" doc:"Setup of the firecracker driver."`
}

// defaultBlockedCIDRs is sandbox.blocked_cidrs when the key is absent.
func defaultBlockedCIDRs() []string {
	return []string{
		"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16",
		"::1/128", "fc00::/7", "fe80::/10",
	}
}

// blockedCIDRs are the CIDRs of sandbox.blocked_cidrs as written (the default
// for an absent key); an invalid entry is an error naming it.
func (c sandboxConfig) blockedCIDRs() ([]string, []netip.Prefix, error) {
	list := c.BlockedCIDRs
	if list == nil {
		list = defaultBlockedCIDRs()
	}
	prefixes := make([]netip.Prefix, 0, len(list))
	for i, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, nil, fmt.Errorf("sandbox.blocked_cidrs[%d]: %q is not a CIDR: %w", i, s, err)
		}
		prefixes = append(prefixes, p.Masked())
	}
	return list, prefixes, nil
}

// sandboxProxyConfig is one entry of sandbox.proxies.
type sandboxProxyConfig struct {
	// Name is the CP proxy the gateway forwards to.
	Name string `yaml:"name" doc:"The proxy the gateway forwards to: its name on the control plane. Required."`
	// Hosts are the exact hosts the proxy claims.
	Hosts []string `yaml:"hosts" doc:"The exact hosts the proxy claims: plain lower case DNS names, no port (443 only), scheme, path or wildcard. A tool of the sandbox reaches them through HTTPS_PROXY, and the worker sends their requests to the proxy. A host belongs to one proxy of the worker, whether it is a plugin's or an entry's. An entry with hosts needs a proxy of its name on the control plane. Default none."`
	// Env is the body of a function of url and token that returns the
	// variables the sandbox gets, as an object of strings.
	Env string `yaml:"env" doc:"The body of a JavaScript function that runs at every grant with url (the address of the gateway in the sandbox) and token, and returns a map of environment variables for the commands of the sandbox. A script error or timeout is an error naming the proxy. It is the only source of the variables of a sandbox."`
	// Port is the fixed port of the gateway inside the sandbox
	// (1024-65535, unique; firecracker driver only); 0: automatic.
	Port int `yaml:"port" doc:"Fixed port the gateway listens on inside the sandbox, between 1024 and 65535 and unique among the entries, so a file written into the sandbox (a hosts.toml) can name it; firecracker driver only. Default automatic ports that skip the fixed ones."`
	// Token is empty (the gateway requires a granted token) or none (it
	// accepts requests without one; firecracker driver only).
	Token string `yaml:"token" doc:"none lets the gateway of the proxy accept requests without a token (firecracker driver only; other values are errors): such a request is attributed to the only current grant of the sandbox, to an access without job and push rights when there are several, and gets 401 when there is none; the Authorization and X-Api-Key headers are still stripped. Default empty: the gateway requires a granted token."`
}

// compileProxies checks the names and compiles the env scripts.
func (c sandboxConfig) compileProxies() ([]worker.Proxy, error) {
	out := make([]worker.Proxy, 0, len(c.Proxies))
	seen := map[string]bool{}
	ports := map[int]string{}
	for i, p := range c.Proxies {
		if p.Name == "" {
			return nil, fmt.Errorf("sandbox.proxies[%d]: name is required", i)
		}
		if c.Driver != "firecracker" {
			return nil, fmt.Errorf("sandbox.proxies: proxy %s needs sandbox.driver firecracker: the host driver has no entrance and decrypts nothing, so its tools would reach the real host with a dummy key", p.Name)
		}
		for _, h := range p.Hosts {
			if err := plugin.CheckHost(h); err != nil {
				return nil, fmt.Errorf("sandbox.proxies: proxy %s: %w", p.Name, err)
			}
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("sandbox.proxies: proxy %s is listed twice", p.Name)
		}
		seen[p.Name] = true
		if p.Name == core.ToolServer {
			return nil, fmt.Errorf("sandbox.proxies: %s is the tool server, not a proxy", p.Name)
		}
		if p.Name == core.Entrance {
			return nil, fmt.Errorf("sandbox.proxies: %s is the entrance, not a proxy", p.Name)
		}
		if p.Port != 0 {
			if c.Driver != "firecracker" {
				return nil, fmt.Errorf("sandbox.proxies: proxy %s: port needs sandbox.driver firecracker", p.Name)
			}
			if p.Port < 1024 || p.Port > 65535 {
				return nil, fmt.Errorf("sandbox.proxies: proxy %s: port %d is not in 1024-65535", p.Name, p.Port)
			}
			if other, dup := ports[p.Port]; dup {
				return nil, fmt.Errorf("sandbox.proxies: proxy %s: port %d is also the port of %s", p.Name, p.Port, other)
			}
			ports[p.Port] = p.Name
		}
		switch p.Token {
		case "":
		case "none":
			if c.Driver != "firecracker" {
				return nil, fmt.Errorf("sandbox.proxies: proxy %s: token none needs sandbox.driver firecracker", p.Name)
			}
		default:
			return nil, fmt.Errorf("sandbox.proxies: proxy %s: token %q is not none", p.Name, p.Token)
		}
		sc, err := script.Compile("sandbox.proxies."+p.Name+".env", worker.EnvParams, p.Env)
		if err != nil {
			return nil, fmt.Errorf("sandbox.proxies: %w", err)
		}
		out = append(out, worker.Proxy{Name: p.Name, Env: worker.ScriptEnv(sc), Port: p.Port, NoToken: p.Token == "none", Hosts: slices.Clone(p.Hosts)})
	}
	return out, nil
}

// workerProxies are the gateways the worker serves in every sandbox: the sandbox
// side of the plugins' proxies and the hand-written ones of sandbox.proxies,
// and the git proxy name. A hand-written proxy named like a plugin's is an
// error. The host driver has no gateways for the plugins' proxies; the worker
// logs that once.
func workerProxies(cfg workerConfig, logger *slog.Logger) ([]worker.Proxy, string, error) {
	hand, err := cfg.Sandbox.compileProxies()
	if err != nil {
		return nil, "", err
	}
	pl, err := workerSandboxPlugins(cfg.Plugins)
	if err != nil {
		return nil, "", err
	}
	if err := plugin.CheckProxyClashes(pl.byPlugin, proxyNames(hand)); err != nil {
		return nil, "", fmt.Errorf("sandbox.proxies: %w", err)
	}
	if err := checkProxyHosts(pl.proxies, hand); err != nil {
		return nil, "", fmt.Errorf("sandbox.proxies: %w", err)
	}
	if cfg.Sandbox.Driver != "firecracker" {
		logger.Info("sandbox.access is not enforced by the host driver: the plugins' proxies get no gateway")
		return hand, pl.gitProxy, nil
	}
	ports := map[int]string{}
	for _, p := range hand {
		if p.Port != 0 {
			ports[p.Port] = p.Name
		}
	}
	out := make([]worker.Proxy, 0, len(pl.proxies)+len(hand))
	for _, px := range pl.proxies {
		if px.Port != 0 {
			if px.Port < 1024 || px.Port > 65535 {
				return nil, "", fmt.Errorf("proxy %s: port %d is not in 1024-65535", px.Name, px.Port)
			}
			if other, dup := ports[px.Port]; dup {
				return nil, "", fmt.Errorf("proxy %s: port %d is also the port of %s", px.Name, px.Port, other)
			}
			ports[px.Port] = px.Name
		}
		out = append(out, worker.Proxy{Name: px.Name, Env: px.Env, Port: px.Port, NoToken: px.NoToken, Hosts: px.Hosts, Daemon: px.Daemon})
	}
	return append(out, hand...), pl.gitProxy, nil
}

// checkProxyHosts checks the merged list of the worker's sandbox proxies, the
// plugins' and the hand-written ones, for a host with two owners. The script
// plugins' proxies are checked against the same list when they load or sync
// (scriptplugin.WorkerSet.CheckAgainst).
func checkProxyHosts(plugins []plugin.SandboxProxy, hand []worker.Proxy) error {
	return plugin.CheckHostClashes(fixedProxies(plugins, hand))
}

// fixedProxies are the proxies of the plugins and the hand-written ones, which
// a script plugin's hosts are checked against.
func fixedProxies(plugins []plugin.SandboxProxy, hand []worker.Proxy) []plugin.SandboxProxy {
	out := slices.Clone(plugins)
	for _, p := range hand {
		out = append(out, plugin.SandboxProxy{Name: p.Name, Hosts: p.Hosts})
	}
	return out
}

// proxyNames are the names of the proxies, in order.
func proxyNames(proxies []worker.Proxy) []string {
	names := make([]string, len(proxies))
	for i, p := range proxies {
		names[i] = p.Name
	}
	return names
}

// firecrackerConfig is the firecracker driver's setup.
type firecrackerConfig struct {
	// Rootfs is the sandbox rootfs artifact: a registry reference or
	// local:<name> (default ghcr.io/glothriel/orc/sandbox-rootfs:<version>, local:sandbox-rootfs
	// for a dev build).
	Rootfs string `yaml:"rootfs" doc:"Root filesystem artifact (the sandbox image as ext4): a registry reference or local:<name>, a cache entry. Default ghcr.io/glothriel/orc/sandbox-rootfs:<version>, local:sandbox-rootfs in a dev build."`
	// Boot is the kernel and initrd artifact (default
	// ghcr.io/glothriel/orc/sandbox-boot:<version>, local:sandbox-boot for dev).
	Boot string `yaml:"boot" doc:"Kernel and initrd artifact. Default ghcr.io/glothriel/orc/sandbox-boot:<version>, local:sandbox-boot in a dev build."`
	// Cache is the artifact cache (default ~/.orc/artifacts).
	Cache string `yaml:"cache" doc:"Where pulled artifacts are stored, by digest; orc sandbox pull fills it. Registry credentials come from the docker config. Default ~/.orc/artifacts."`
	// Runner is the runner image (default ghcr.io/glothriel/orc/sandbox-runner:<version>,
	// orc-sandbox-runner for a dev build).
	Runner string `yaml:"runner" doc:"Runner docker image. Default ghcr.io/glothriel/orc/sandbox-runner:<version>, orc-sandbox-runner in a dev build."`
	// Images are more rootfs artifacts by image name, each a registry
	// reference or local:<name>; default is the reserved name of rootfs.
	Images    map[string]string `yaml:"images" doc:"Extra images a workflow may pick with sandbox.image: image name to artifact reference (as rootfs). A name matches ^[a-z0-9][a-z0-9-]{0,30}$; default is reserved for rootfs. All are resolved at start. The worker registers default and these names. The host driver warns when it is set and ignores images. Default none."`
	VCPUs     int               `yaml:"vcpus" doc:"vCPUs of the microVM. Default 2."`
	MemoryMiB int               `yaml:"memory_mib" doc:"Memory of the microVM in MiB. Default 2048."`
	// DiskSizeGiB is the writable disk per sandbox (default 20).
	DiskSizeGiB int `yaml:"disk_size_gib" doc:"Writable disk per sandbox in GiB. Default 20."`
}

// imageName is the form of an image name.
var imageName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// checkImages fails on an image name that is malformed, is default or has
// no artifact reference.
func (f firecrackerConfig) checkImages() error {
	for _, n := range sortedKeys(f.Images) {
		switch {
		case n == defaultImage:
			return fmt.Errorf("sandbox.firecracker.images: %s is the reserved name of sandbox.firecracker.rootfs", defaultImage)
		case !imageName.MatchString(n):
			return fmt.Errorf("sandbox.firecracker.images: %q is not an image name (%s)", n, imageName)
		case f.Images[n] == "":
			return fmt.Errorf("sandbox.firecracker.images.%s: artifact reference is empty", n)
		}
	}
	return nil
}

// imageNames are the image names the worker registers: default and the
// defined ones for the firecracker driver, none for the host driver.
func (c sandboxConfig) imageNames() []string {
	if c.Driver != "firecracker" {
		return nil
	}
	return append([]string{defaultImage}, sortedKeys(c.Firecracker.Images)...)
}

const defaultImage = "default"

const registryPrefix = "ghcr.io/glothriel/orc/"

// withDefaults fills the empty keys: registry references of the release
// version, or local entries and the local runner image for a dev build.
func (f firecrackerConfig) withDefaults(version string) firecrackerConfig {
	dev := version == "dev"
	def := func(v *string, release, local string) {
		if *v != "" {
			return
		}
		if dev {
			*v = local
		} else {
			*v = release
		}
	}
	def(&f.Rootfs, registryPrefix+"sandbox-rootfs:"+version, "local:sandbox-rootfs")
	def(&f.Boot, registryPrefix+"sandbox-boot:"+version, "local:sandbox-boot")
	def(&f.Runner, registryPrefix+"sandbox-runner:"+version, "orc-sandbox-runner")
	if f.Cache == "" {
		f.Cache = resolvePath("", "~/.orc/artifacts")
	}
	return f
}

// pullArtifacts resolves the artifacts into the cache and returns the
// directories of the images (default included) and of boot.
func pullArtifacts(ctx context.Context, f firecrackerConfig, logger *slog.Logger) (images map[string]string, bootDir string, err error) {
	p := &artifact.Puller{Cache: artifact.Cache{Dir: f.Cache}, Logger: logger}
	images = map[string]string{}
	if images[defaultImage], err = p.Rootfs(ctx, f.Rootfs); err != nil {
		return nil, "", fmt.Errorf("sandbox.firecracker.rootfs: %w", err)
	}
	for _, n := range sortedKeys(f.Images) {
		if images[n], err = p.Rootfs(ctx, f.Images[n]); err != nil {
			return nil, "", fmt.Errorf("sandbox.firecracker.images.%s: %w", n, err)
		}
	}
	if bootDir, err = p.Boot(ctx, f.Boot); err != nil {
		return nil, "", fmt.Errorf("sandbox.firecracker.boot: %w", err)
	}
	return images, bootDir, nil
}

// sandboxDriver returns the configured driver; its state lives under
// <root>/sandboxes. The firecracker driver's artifacts are pulled here.
func sandboxDriver(ctx context.Context, cfg workerConfig, logger *slog.Logger) (core.SandboxDriver, error) {
	root := filepath.Join(cfg.Root, "sandboxes")
	switch cfg.Sandbox.Driver {
	case "", "host":
		f := cfg.Sandbox.Firecracker
		if f.Rootfs != "" || f.Boot != "" {
			logger.Warn("sandbox.firecracker.rootfs and boot are ignored by the host driver")
		}
		if len(f.Images) > 0 {
			logger.Warn("sandbox.firecracker.images is ignored by the host driver")
		}
		if cfg.Sandbox.SleepMode != "" {
			logger.Warn("sandbox.sleep_mode is ignored by the host driver")
		}
		if cfg.Sandbox.MinFreeDisk != "" {
			logger.Warn("sandbox.min_free_disk is ignored by the host driver")
		}
		return host.Driver{Root: root}, nil
	case "firecracker":
		f := cfg.Sandbox.Firecracker.withDefaults(version)
		images, bootDir, err := pullArtifacts(ctx, f, logger)
		if err != nil {
			return nil, err
		}
		minFree, err := parseMinFreeDisk(cfg.Sandbox.MinFreeDisk)
		if err != nil {
			return nil, err
		}
		blocked, _, err := cfg.Sandbox.blockedCIDRs()
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
		return firecracker.New(firecracker.Config{MinFreeDisk: minFree, RootfsDir: images[defaultImage], Images: images, BootDir: bootDir, Runner: f.Runner, Root: root, VCPUs: f.VCPUs, MemoryMiB: f.MemoryMiB, DiskSizeGiB: f.DiskSizeGiB, SleepMode: cfg.Sandbox.SleepMode, BlockedCIDRs: blocked}), nil
	default:
		return nil, fmt.Errorf("config: sandbox.driver: %q is not host or firecracker", cfg.Sandbox.Driver)
	}
}

// parseMinFreeDisk reads sandbox.min_free_disk; empty is 0, the default.
func parseMinFreeDisk(v string) (uint64, error) {
	if v == "" {
		return 0, nil
	}
	n, err := humanize.ParseBytes(v)
	if err != nil {
		return 0, fmt.Errorf("config: sandbox.min_free_disk: %w", err)
	}
	return n, nil
}

func sandboxCommand() *cli.Command {
	return &cli.Command{
		Name:  "sandbox",
		Usage: "sandboxes of a worker",
		Subcommands: []*cli.Command{{
			Name:  "pull",
			Usage: "resolve and pull the firecracker rootfs and boot artifacts into the cache and print the cache directory and digests",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "config", Value: "worker.yaml"},
				&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
			},
			Action: sandboxPullAction,
		}, {
			Name:      "run",
			Usage:     "run a command in a new sandbox of the worker's driver, with the proxies served through the CP; the sandbox is destroyed afterwards",
			ArgsUsage: "-- <command> [args...]",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "config", Value: "worker.yaml"},
				&cli.StringSliceFlag{Name: "access", Usage: "proxy to grant the command (repeatable); default: all the worker's proxies"},
				&cli.StringSliceFlag{Name: "repo", Usage: "repository (owner/name) the command works in, as the workspace's repositories of a job (repeatable); the git host proxy serves these"},
				&cli.BoolFlag{Name: "debug", Usage: "debug logging"},
			},
			Action: sandboxRunAction,
		}},
	}
}

func sandboxPullAction(c *cli.Context) error {
	cfg, err := loadWorkerConfig(c.String("config"))
	if err != nil {
		return err
	}
	if cfg.Sandbox.Driver != "firecracker" {
		return fmt.Errorf("sandbox pull: sandbox.driver is %q, not firecracker", cfg.Sandbox.Driver)
	}
	f := cfg.Sandbox.Firecracker.withDefaults(version)
	images, bootDir, err := pullArtifacts(c.Context, f, newLogger(c))
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.App.Writer, "cache: %s\n", f.Cache)
	for _, n := range sortedKeys(images) {
		_, _ = fmt.Fprintf(c.App.Writer, "image %s: %s\n", n, filepath.Base(images[n]))
	}
	_, _ = fmt.Fprintf(c.App.Writer, "boot: %s\n", filepath.Base(bootDir))
	return nil
}

func sandboxRunAction(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("sandbox run: no command")
	}
	cfg, err := loadWorkerConfig(c.String("config"))
	if err != nil {
		return err
	}
	if cfg.CP.Addr == "" || cfg.CP.Token == "" {
		return fmt.Errorf("config: cp.addr and cp.token are required")
	}
	token, err := envToken("cp.token", cfg.CP.Token)
	if err != nil {
		return err
	}
	driver, err := sandboxDriver(c.Context, cfg, newLogger(c))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
	defer stop()
	tunnel := grpctransport.NewEgressClient(cfg.CP.Addr, token)
	defer func() { _ = tunnel.Close() }()
	proxies, _, err := workerProxies(cfg, newLogger(c))
	if err != nil {
		return err
	}
	granted, err := grantedProxies(proxies, c.StringSlice("access"))
	if err != nil {
		return err
	}
	code, err := runInSandbox(ctx, gatewayDriver(driver, tunnel, proxies, cfg.Sandbox, newLogger(c)), grantAccess(granted, c.StringSlice("repo")), core.SandboxExec{Args: c.Args().Slice(), Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, newLogger(c))
	if err != nil {
		return err
	}
	if code != 0 {
		return cli.Exit("", code)
	}
	return nil
}

// gatewayDriver is the worker's gateways over driver: the firecracker driver's
// sandboxes get the entrance, which refuses the blocked addresses of cfg.
func gatewayDriver(driver core.SandboxDriver, tunnel core.EgressTunnel, proxies []worker.Proxy, cfg sandboxConfig, logger *slog.Logger) worker.GatewayDriver {
	gw := worker.GatewayDriver{Driver: driver, Tunnel: tunnel, Proxies: proxies, Logger: logger}
	if cfg.Driver == "firecracker" {
		_, blocked, _ := cfg.blockedCIDRs() // checked at start-up
		gw.Entrance, gw.Dialer = true, worker.Dialer{Blocked: blocked}
	}
	return gw
}

// runInSandbox runs a command in a new sandbox of gw (granted to the command
// with access) and destroys the sandbox.
func runInSandbox(ctx context.Context, gw worker.GatewayDriver, access core.JobGrant, cmd core.SandboxExec, logger *slog.Logger) (int, error) {
	proxies := gw.Proxies
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return 0, fmt.Errorf("sandbox id: %w", err)
	}
	id := "run-" + hex.EncodeToString(b)
	sb, err := gw.Create(ctx, core.SandboxSpec{ID: id})
	if err != nil {
		return 0, err
	}
	defer func() { _ = sb.Destroy(context.WithoutCancel(ctx)) }()
	grant, err := sb.Grant(access)
	if err != nil {
		return 0, err
	}
	defer sb.Revoke(grant.Token)
	env := maps.Clone(grant.Env)
	maps.Copy(env, cmd.Env)
	cmd.Env = env
	logger.Info("sandbox started", "id", id, "proxies", proxyNames(proxies))
	code, err := sb.Exec(ctx, cmd)
	if err != nil {
		return 0, fmt.Errorf("sandbox run: %w", err)
	}
	return code, nil
}

// grantedProxies are the proxies `orc sandbox run` grants: the named ones, or
// all without names.
func grantedProxies(proxies []worker.Proxy, names []string) ([]string, error) {
	all := proxyNames(proxies)
	if len(names) == 0 {
		return all, nil
	}
	for _, n := range names {
		if !slices.Contains(all, n) {
			return nil, fmt.Errorf("sandbox run: --access %s is not a proxy of the worker", n)
		}
	}
	return names, nil
}

// grantAccess is the access to the named gateways, the tool server included,
// with repos as the workspace's repositories.
func grantAccess(granted, repos []string) core.JobGrant {
	access := core.JobGrant{Repos: repos}
	for _, g := range granted {
		if g == core.ToolServer {
			access.Tools = true
			continue
		}
		if access.Access == nil {
			access.Access = map[string]map[string]any{}
		}
		access.Access[g] = map[string]any{}
	}
	return access
}
