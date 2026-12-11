// Package access decides who may do what. It holds the fixed permission
// catalog, the starter roles and the single permission check used everywhere.
package access

import "slices"

// Permission names one kind of action on one kind of thing.
type Permission string

// Info describes a permission for display.
type Info struct {
	Name        Permission
	Area        string
	Description string
}

// The permission catalog. Names are stored in the database, so a name must
// never be reused for a different meaning.
const (
	ServerView         Permission = "server.view"
	ServerEnroll       Permission = "server.enroll"
	ServerEdit         Permission = "server.edit"
	ServerRemove       Permission = "server.remove"
	ServerUpgradeAgent Permission = "server.upgrade_agent"
	ServerInstallSSH   Permission = "server.install_ssh"
	TerminalOpen       Permission = "terminal.open"
	MetricsView        Permission = "metrics.view"

	ContainerView         Permission = "container.view"
	ContainerViewEnv      Permission = "container.view_env"
	ContainerLogs         Permission = "container.logs"
	ContainerCreate       Permission = "container.create"
	ContainerEdit         Permission = "container.edit"
	ContainerStartStop    Permission = "container.start_stop"
	ContainerRemove       Permission = "container.remove"
	ContainerExec         Permission = "container.exec"
	ContainerPublishPorts Permission = "container.publish_ports"

	ImageView   Permission = "image.view"
	ImagePull   Permission = "image.pull"
	ImageRemove Permission = "image.remove"

	VolumeView   Permission = "volume.view"
	VolumeCreate Permission = "volume.create"
	VolumeRemove Permission = "volume.remove"

	NetworkView   Permission = "network.view"
	NetworkCreate Permission = "network.create"
	NetworkRemove Permission = "network.remove"

	SystemPrune Permission = "system.prune"

	RegistryView   Permission = "registry.view"
	RegistryManage Permission = "registry.manage"

	PreviewView   Permission = "preview.view"
	PreviewCreate Permission = "preview.create"
	PreviewRemove Permission = "preview.remove"

	ComposeView     Permission = "compose.view"
	ComposeViewFile Permission = "compose.view_file"
	ComposeDeploy   Permission = "compose.deploy"
	ComposeRemove   Permission = "compose.remove"

	AlertView   Permission = "alert.view"
	AlertManage Permission = "alert.manage"

	CheckView   Permission = "check.view"
	CheckManage Permission = "check.manage"

	BackupView    Permission = "backup.view"
	BackupManage  Permission = "backup.manage"
	BackupRestore Permission = "backup.restore"

	AuditView Permission = "audit.view"

	SwarmView             Permission = "swarm.view"
	SwarmManageNodes      Permission = "swarm.manage_nodes"
	SwarmManageMembership Permission = "swarm.manage_membership"
	SwarmJoinTokens       Permission = "swarm.join_tokens"
	ServiceView           Permission = "service.view"
	ServiceLogs           Permission = "service.logs"
	ServiceDeploy         Permission = "service.deploy"
	ServiceRemove         Permission = "service.remove"
	StackDeploy           Permission = "stack.deploy"
	StackRemove           Permission = "stack.remove"
	SecretView            Permission = "secret.view"
	SecretManage          Permission = "secret.manage"

	// SettingsManage is Kaze-wide: held for any group, it changes the
	// settings of all of Kaze.
	SettingsManage Permission = "settings.manage"
)

// Areas group the permissions on the role editor.
const (
	areaAlerts     = "Alerts"
	areaAudit      = "Audit"
	areaCompose    = "Compose"
	areaContainers = "Containers"
	areaImages     = "Images"
	areaNetworks   = "Networks"
	areaPreviews   = "Previews"
	areaRegistries = "Registries"
	areaServers    = "Servers"
	areaSettings   = "Settings"
	areaSwarm      = "Swarm"
	areaUptime     = "Uptime"
	areaBackups    = "Backups"
	areaSystem     = "System"
	areaVolumes    = "Volumes"
)

var catalog = []Info{
	{Name: ServerView, Area: areaServers, Description: "See the server, its status and Docker information"},
	{Name: ServerEnroll, Area: areaServers, Description: "Create enrollment tokens for the group; replace a server's agent credential"},
	{Name: ServerEdit, Area: areaServers, Description: "Rename a server"},
	{Name: ServerRemove, Area: areaServers, Description: "Remove a server and revoke its agent"},
	{Name: ServerUpgradeAgent, Area: areaServers, Description: "Trigger an agent upgrade"},
	{Name: ServerInstallSSH, Area: areaServers, Description: "Install and repair agents over SSH; Kaze connects to the address typed in"},
	{Name: TerminalOpen, Area: areaServers, Description: "Open a host terminal"},
	{Name: MetricsView, Area: areaServers, Description: "See live and historical metrics"},

	{Name: ContainerView, Area: areaContainers, Description: "List and inspect containers; live stats"},
	{Name: ContainerViewEnv, Area: areaContainers, Description: "See environment variables unhidden"},
	{Name: ContainerLogs, Area: areaContainers, Description: "Read container logs"},
	{Name: ContainerCreate, Area: areaContainers, Description: "Create containers"},
	{Name: ContainerEdit, Area: areaContainers, Description: "Edit and recreate a container"},
	{Name: ContainerStartStop, Area: areaContainers, Description: "Start, stop, restart, kill, pause and unpause"},
	{Name: ContainerRemove, Area: areaContainers, Description: "Remove containers"},
	{Name: ContainerExec, Area: areaContainers, Description: "Open a shell inside a container"},
	{Name: ContainerPublishPorts, Area: areaContainers, Description: "Create or edit a container with a port open to the internet"},

	{Name: ImageView, Area: areaImages, Description: "List and inspect images"},
	{Name: ImagePull, Area: areaImages, Description: "Pull and tag images"},
	{Name: ImageRemove, Area: areaImages, Description: "Remove images"},

	{Name: VolumeView, Area: areaVolumes, Description: "List and inspect volumes"},
	{Name: VolumeCreate, Area: areaVolumes, Description: "Create volumes"},
	{Name: VolumeRemove, Area: areaVolumes, Description: "Remove volumes"},

	{Name: NetworkView, Area: areaNetworks, Description: "List and inspect networks"},
	{Name: NetworkCreate, Area: areaNetworks, Description: "Create networks; connect and disconnect containers"},
	{Name: NetworkRemove, Area: areaNetworks, Description: "Remove networks"},

	{Name: SystemPrune, Area: areaSystem, Description: "Prune unused images, volumes, networks and build cache"},

	{Name: RegistryView, Area: areaRegistries, Description: "See which private registries the group has"},
	{Name: RegistryManage, Area: areaRegistries, Description: "Add, change and remove registry logins"},

	{Name: PreviewView, Area: areaPreviews, Description: "See open previews"},
	{Name: PreviewCreate, Area: areaPreviews, Description: "Open a preview URL for a container"},
	{Name: PreviewRemove, Area: areaPreviews, Description: "Close a preview"},

	{Name: ComposeView, Area: areaCompose, Description: "List projects and their containers"},
	{Name: ComposeViewFile, Area: areaCompose, Description: "Read the stored Compose and .env files"},
	{Name: ComposeDeploy, Area: areaCompose, Description: "Save a new version, deploy, roll back, import"},
	{Name: ComposeRemove, Area: areaCompose, Description: "Take a project down and delete it"},

	{Name: AlertView, Area: areaAlerts, Description: "See rules and past alerts"},
	{Name: AlertManage, Area: areaAlerts, Description: "Create and change rules and delivery channels"},

	{Name: CheckView, Area: areaUptime, Description: "See uptime checks, their history and outages"},
	{Name: CheckManage, Area: areaUptime, Description: "Create, change and delete uptime checks; Kaze calls the address typed in"},

	{Name: BackupView, Area: areaBackups, Description: "See backup plans, destinations, runs and backups"},
	{Name: BackupManage, Area: areaBackups, Description: "Create and change backup plans and destinations; holds the storage keys. A plan that runs a command in a container also needs Open a shell inside a container"},
	{Name: BackupRestore, Area: areaBackups, Description: "Restore a backup into a volume, also over the files of an existing one"},

	{Name: AuditView, Area: areaAudit, Description: "Read audit entries for the group's servers"},

	{Name: SwarmView, Area: areaSwarm, Description: "See clusters and nodes"},
	{Name: SwarmManageNodes, Area: areaSwarm, Description: "Promote, demote, drain, label and remove nodes"},
	{Name: SwarmManageMembership, Area: areaSwarm, Description: "Init, join and leave"},
	{Name: SwarmJoinTokens, Area: areaSwarm, Description: "Read and rotate join tokens"},
	{Name: ServiceView, Area: areaSwarm, Description: "List and inspect services and tasks"},
	{Name: ServiceLogs, Area: areaSwarm, Description: "Read service logs"},
	{Name: ServiceDeploy, Area: areaSwarm, Description: "Create, update, scale and roll back services"},
	{Name: ServiceRemove, Area: areaSwarm, Description: "Remove services"},
	{Name: StackDeploy, Area: areaSwarm, Description: "Deploy and roll back stacks"},
	{Name: StackRemove, Area: areaSwarm, Description: "Remove stacks"},
	{Name: SecretView, Area: areaSwarm, Description: "List secrets and configs by name"},
	{Name: SecretManage, Area: areaSwarm, Description: "Create and remove secrets and configs"},

	{Name: SettingsManage, Area: areaSettings, Description: "Change Kaze-wide settings, such as the setup script. It applies to all of Kaze, whatever group it is given for"},
}

// known is the catalog as a set, for lookups.
var known = func() map[Permission]struct{} {
	m := make(map[Permission]struct{}, len(catalog))
	for _, p := range catalog {
		m[p.Name] = struct{}{}
	}

	return m
}()

// Catalog returns every permission, in display order.
func Catalog() []Info {
	return slices.Clone(catalog)
}

// Valid reports whether name is in the catalog.
func Valid(name string) bool {
	_, ok := known[Permission(name)]

	return ok
}

// StarterRole is a role created on first start. Starter roles can be edited,
// copied or deleted afterwards like any other role.
type StarterRole struct {
	Name        string
	Description string
	Permissions []Permission
}

// StarterRoles returns the Admin, Operator and Viewer definitions.
func StarterRoles() []StarterRole {
	viewer := []Permission{
		ServerView, MetricsView,
		ContainerView, ContainerLogs,
		ImageView, VolumeView, NetworkView,
		RegistryView, PreviewView, ComposeView, AlertView, CheckView, BackupView, AuditView,
		SwarmView, ServiceView, ServiceLogs, SecretView,
	}

	operator := slices.Concat(viewer, []Permission{
		ContainerViewEnv, ContainerCreate, ContainerEdit, ContainerStartStop, ContainerRemove,
		ImagePull, ImageRemove,
		VolumeCreate, VolumeRemove,
		NetworkCreate, NetworkRemove,
		PreviewCreate, PreviewRemove,
		ComposeViewFile, ComposeDeploy, ComposeRemove,
		ServiceDeploy, ServiceRemove, StackDeploy, StackRemove,
	})

	admin := make([]Permission, 0, len(catalog))
	for _, p := range catalog {
		admin = append(admin, p.Name)
	}

	slices.Sort(viewer)
	slices.Sort(operator)
	slices.Sort(admin)

	return []StarterRole{
		{
			Name:        "Admin",
			Description: "Everything in the catalog, including shells, public ports and server management.",
			Permissions: admin,
		},
		{
			Name:        "Operator",
			Description: "Day-to-day work: run and change containers, images, volumes, networks, previews and deploys.",
			Permissions: operator,
		},
		{
			Name: "Viewer",
			Description: "Read-only: see resources, logs and metrics. " +
				"Secrets in environment variables and stored files stay hidden.",
			Permissions: viewer,
		},
	}
}
