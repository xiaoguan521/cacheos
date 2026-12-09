package version

// Release describes the auditable product-to-upstream mapping shown in the
// admin About page. The dataplane build writes the same values to BUILDINFO
// and SBOM; keeping the small release index here makes the mapping available
// to the console without reading a source-tree-relative file at runtime.
type Release struct {
	Product        string   `json:"product"`
	Upstream       string   `json:"upstream"`
	UpstreamCommit string   `json:"upstream_commit"`
	Patches        []string `json:"patches"`
	CVEs           []string `json:"cves"`
}

var Releases = []Release{
	{
		Product:        "0.2.6",
		Upstream:       "valkey 9.1.5",
		UpstreamCommit: "0c5bff54799b795a4c8c960a93a54febaa907ed2",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs: []string{
			"CVE-2026-125939",
			"CVE-2026-125940",
			"CVE-2026-125941",
			"CVE-2026-125943",
			"CVE-2026-125944",
			"CVE-2026-125945",
			"CVE-2026-125946",
			"CVE-2026-125947",
		},
	},
	{
		Product:        "0.2.5",
		Upstream:       "valkey 9.1.4",
		UpstreamCommit: "8efb5bb3dd3b69f707777352a105bbea911affd3",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{},
	},
	{
		Product:        "0.2.4",
		Upstream:       "valkey 9.1.4",
		UpstreamCommit: "8efb5bb3dd3b69f707777352a105bbea911affd3",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{"CVE-2026-130822"},
	},
	{
		Product:        "0.2.3",
		Upstream:       "valkey 9.1.3",
		UpstreamCommit: "29173b67508b2de4c0f0ed551f3b47cf19fc3ca8",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{},
	},
	{
		Product:        "0.2.2",
		Upstream:       "valkey 9.1.3",
		UpstreamCommit: "29173b67508b2de4c0f0ed551f3b47cf19fc3ca8",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{},
	},
	{
		Product:        "0.2.1",
		Upstream:       "valkey 9.1.3",
		UpstreamCommit: "29173b67508b2de4c0f0ed551f3b47cf19fc3ca8",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{},
	},
	{
		Product:        "0.2.0",
		Upstream:       "valkey 9.1.3",
		UpstreamCommit: "29173b67508b2de4c0f0ed551f3b47cf19fc3ca8",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{},
	},
	{
		Product:        "0.1.0",
		Upstream:       "valkey 9.1.3",
		UpstreamCommit: "29173b67508b2de4c0f0ed551f3b47cf19fc3ca8",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{},
	},
	{
		Product:        "1.0.0-dev",
		Upstream:       "valkey 9.1.3",
		UpstreamCommit: "29173b67508b2de4c0f0ed551f3b47cf19fc3ca8",
		Patches:        []string{"0001-sycache-rename.patch"},
		CVEs:           []string{},
	},
}
