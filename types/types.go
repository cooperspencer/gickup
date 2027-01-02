package types

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/gitcmd"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/google/go-github/v74/github"
	"github.com/gookit/color"
	"github.com/robfig/cron/v3"
	"github.com/rs/zerolog/log"
)

// Destination TODO.
type Destination struct {
	Gitlab    []GenRepo    `yaml:"gitlab"`
	Local     []Local      `yaml:"local"`
	Github    []GenRepo    `yaml:"github"`
	Gitea     []GenRepo    `yaml:"gitea"`
	Gitee     []GenRepo    `yaml:"gitee"`
	Gogs      []GenRepo    `yaml:"gogs"`
	OneDev    []GenRepo    `yaml:"onedev"`
	Sourcehut []GenRepo    `yaml:"sourcehut"`
	FRG       []GenRepo    `yaml:"frg"`
	S3        []S3Repo     `yaml:"s3"`
	AzureBlob []AzureBlob  `yaml:"azureblob"`
	WebDAV    []WebDAVRepo `yaml:"webdav"`
	Radicle   []Radicle    `yaml:"radicle"`
}

// Count TODO.
func (dest Destination) Count() int {
	return len(dest.Gogs) +
		len(dest.Gitea) +
		len(dest.Gitee) +
		len(dest.Local) +
		len(dest.Github) +
		len(dest.Gitlab) +
		len(dest.OneDev) +
		len(dest.Sourcehut) +
		len(dest.FRG) +
		len(dest.S3) +
		len(dest.AzureBlob) +
		len(dest.WebDAV) +
		len(dest.Radicle)
}

// Radicle : The configuration for mirroring to Radicle.
// Repositories are initialized with `rad init` and pushed into the local
// Radicle storage through the git-remote-rad helper, signed with the key of
// the profile in RAD_HOME. When that key has a passphrase, export it in the
// RAD_PASSPHRASE environment variable, which rad reads itself.
type Radicle struct {
	Force      bool   `yaml:"force"`      // overwrite diverged refs on the mirror (non-fast-forward updates)
	Prune      bool   `yaml:"prune"`      // delete refs on the mirror that no longer exist upstream
	Visibility string `yaml:"visibility"` // public, private or source, default: source
	Issues     bool   `yaml:"issues"`     // [NOT YET SUPPORTED] recreate upstream issues as radicle issues (source must also fetch them with issues: true)
}

// Local TODO.
type Local struct {
	Bare       bool   `yaml:"bare"`
	Mirror     bool   `yaml:"mirror"`
	Path       string `yaml:"path"`
	Structured bool   `yaml:"structured"`
	Zip        bool   `yaml:"zip"`
	Keep       int    `yaml:"keep"`
	LFS        bool   `yaml:"lfs"`
	GitCMD     bool   `yaml:"gitcmd"`
	GC         bool   `yaml:"gc"`
}

// WebUIConfig holds web interface settings.
type WebUIConfig struct {
	Addr string `yaml:"addr"`
}

// Conf TODO.
type Conf struct {
	Source      Source      `yaml:"source"`
	Destination Destination `yaml:"destination"`
	Cron        string      `yaml:"cron"`
	GitCMD      bool        `yaml:"gitcmd"`
	Log         Logging     `yaml:"log"`
	Metrics     Metrics     `yaml:"metrics"`
	WebUI       WebUIConfig `yaml:"webui"`
}

// PrometheusConfig TODO.
type PrometheusConfig struct {
	ListenAddr string `yaml:"listen_addr"`
	Endpoint   string `yaml:"endpoint"`
}

// HeartbeatConfig TODO.
type HeartbeatConfig struct {
	URLs        []string `yaml:"urls"`
	FailureURLs []string `yaml:"failure_urls"`
}

// PushConfig TODO.
type PushConfig struct {
	User     string `yaml:"user"`
	Password string `yaml:"password"`
	Token    string `yaml:"token"`
	Email    string `yaml:"email"`
	Url      string `yaml:"url"`
}

// AppriseConfig TODO
type AppriseConfig struct {
	Url    string   `yaml:"url"`
	Tags   []string `yaml:"tags"`
	Config string   `yaml:"config"`
	Urls   []string `yaml:"notification_urls"`
}

func (p *PushConfig) ResolveToken() {
	if p.Password != "" {
		p.Password = resolve(p.Password)
	}
	if p.Token != "" {
		p.Token = resolve(p.Token)
	}
	if p.Email != "" {
		p.Email = resolve(p.Email)
	}
}

func resolve(value string) string {
	envtoken := os.Getenv(value)
	if envtoken != "" {
		return envtoken
	}

	return value
}

// PushConfigs TODO.
type PushConfigs struct {
	Ntfy    []*PushConfig    `yaml:"ntfy"`
	Gotify  []*PushConfig    `yaml:"gotify"`
	Apprise []*AppriseConfig `yaml:"apprise"`
}

// Metrics TODO.
type Metrics struct {
	Prometheus  PrometheusConfig `yaml:"prometheus"`
	Heartbeat   HeartbeatConfig  `yaml:"heartbeat"`
	PushConfigs PushConfigs      `yaml:"push"`
}

// Logging TODO.
type Logging struct {
	Timeformat  string      `yaml:"timeformat"`
	FileLogging FileLogging `yaml:"file-logging"`
}

// FileLogging TODO.
type FileLogging struct {
	Dir    string `yaml:"dir"`
	File   string `yaml:"file"`
	MaxAge int    `yaml:"maxage"`
}

// CheckAllValuesOrNone TODO.
func CheckAllValuesOrNone(_ string, theMap map[string]string) bool {
	var missing bool

	for key, value := range theMap {
		if value == "" {
			log.Warn().Str("expectedButMissing", key).
				Msg("A configuration value is expected but not present. Ensure all required configuration is present.")

			missing = true
		}
	}

	return !missing
}

// HasAllPrometheusConf TODO.
func (conf Conf) HasAllPrometheusConf() bool {
	if len(conf.Metrics.Prometheus.ListenAddr) == 0 && len(conf.Metrics.Prometheus.Endpoint) == 0 {
		return false
	}

	checks := map[string]string{
		"listenaddr": conf.Metrics.Prometheus.ListenAddr,
		"endpoint":   conf.Metrics.Prometheus.Endpoint,
	}

	ok := CheckAllValuesOrNone("prometheus", checks)
	if !ok {
		log.Fatal().Str("monitoring", "prometheus").Msg(
			"Fix the values in the configuration.")
	}

	return ok
}

// MissingCronSpec TODO.
func (conf Conf) MissingCronSpec() bool {
	return conf.Cron == ""
}

// ParseCronSpec TODO.
func ParseCronSpec(spec string) (cron.Schedule, error) {
	sched, err := cron.ParseStandard(spec)
	if err != nil {
		log.Error().Str("spec", spec).Msg(err.Error())
	}

	return sched, err
}

// GetNextRun TODO.
func (conf Conf) GetNextRun() (*time.Time, error) {
	if conf.MissingCronSpec() {
		return nil, fmt.Errorf("cron unspecified")
	}

	parsedSched, err := ParseCronSpec(conf.Cron)
	if err != nil {
		return nil, err
	}

	next := parsedSched.Next(time.Now())

	return &next, nil
}

// HasValidCronSpec TODO.
func (conf Conf) HasValidCronSpec() bool {
	if conf.MissingCronSpec() {
		return false
	}

	_, err := ParseCronSpec(conf.Cron)

	return err == nil
}

// Source TODO.
type Source struct {
	Gogs      []GenRepo `yaml:"gogs"`
	Gitlab    []GenRepo `yaml:"gitlab"`
	Github    []GenRepo `yaml:"github"`
	Gitea     []GenRepo `yaml:"gitea"`
	Gitee     []GenRepo `yaml:"gitee"`
	BitBucket []GenRepo `yaml:"bitbucket"`
	OneDev    []GenRepo `yaml:"onedev"`
	Sourcehut []GenRepo `yaml:"sourcehut"`
	Opengist  []GenRepo `yaml:"opengist"`
	FRG       []GenRepo `yaml:"frg"`
	Any       []GenRepo `yaml:"any"`
}

// Count TODO.
func (source Source) Count() int {
	return len(source.Gogs) +
		len(source.Gitea) +
		len(source.Gitee) +
		len(source.BitBucket) +
		len(source.Github) +
		len(source.Gitlab) +
		len(source.OneDev) +
		len(source.Sourcehut) +
		len(source.Opengist) +
		len(source.FRG) +
		len(source.Any)
}

// GenRepo Generell Repo.
type GenRepo struct {
	Token             string     `yaml:"token"`
	TokenFile         string     `yaml:"token_file"`
	User              string     `yaml:"user"`
	Email             string     `yaml:"email"`
	Organization      string     `yaml:"organization"`
	SSH               bool       `yaml:"ssh"`
	SSHKey            string     `yaml:"sshkey"`
	Username          string     `yaml:"username"`
	Password          string     `yaml:"password"`
	URL               string     `yaml:"url"`
	Exclude           []string   `yaml:"exclude"`
	ExcludeOrgs       []string   `yaml:"excludeorgs"`
	Include           []string   `yaml:"include"`
	IncludeOrgs       []string   `yaml:"includeorgs"`
	Issues            bool       `yaml:"issues"`
	Wiki              bool       `yaml:"wiki"`
	Starred           bool       `yaml:"starred"`
	CreateOrg         bool       `yaml:"createorg"`
	Visibility        Visibility `yaml:"visibility"`
	Filter            Filter     `yaml:"filter"`
	Force             bool       `yaml:"force"`
	Contributed       bool       `yaml:"contributed"`
	MirrorInterval    string     `yaml:"mirrorinterval"`
	LFS               bool       `yaml:"lfs"`
	Mirror            Mirror     `yaml:"mirror"`
	Gists             bool       `yaml:"gists"`
	AppID             int64      `yaml:"app_id"`
	AppInstallationID int64      `yaml:"app_installation_id"`
	AppPrivateKeyFile string     `yaml:"app_private_key_file"`
}

// Mirror struct
type Mirror struct {
	MirrorInterval string `yaml:"mirrorinterval"`
	Enabled        bool   `yaml:"enabled"`
}

// Visibility struct
type Visibility struct {
	Repositories  string `yaml:"repositories"`
	Organizations string `yaml:"organizations"`
}

// Filter struct
type Filter struct {
	LastActivityString   string `yaml:"lastactivity"`
	LastActivityDuration time.Duration
	Stars                int      `yaml:"stars"`
	Languages            []string `yaml:"languages"`
	ExcludeArchived      bool     `yaml:"excludearchived"`
	ExcludeForks         bool     `yaml:"excludeforks"`
}

// GetToken TODO.
func (grepo GenRepo) GetToken() string {
	token, err := resolveToken(grepo.Token, grepo.TokenFile)
	if err != nil {
		log.Fatal().
			Str("url", grepo.URL).
			Str("tokenfile", grepo.TokenFile).
			Msg(err.Error())
	}

	return token
}

// HasAppAuth returns true when all GitHub App authentication fields are set.
func (grepo GenRepo) HasAppAuth() bool {
	return grepo.AppID > 0 && grepo.AppInstallationID > 0 && grepo.AppPrivateKeyFile != ""
}

func (f *Filter) ParseDuration() error {
	rest := strings.Trim(f.LastActivityString, " ")
	date := time.Now()
	parsed := false
	if strings.Contains(rest, "y") {
		durs := strings.Split(rest, "y")
		yearsstring := durs[0]
		if len(durs) >= 2 {
			rest = strings.Join(durs[1:], "")
		}
		years, err := strconv.Atoi(yearsstring)
		if err != nil {
			return err
		}
		date = date.AddDate(years*(-1), 0, 0)
		parsed = true
	}
	if strings.Contains(rest, "M") {
		durs := strings.Split(rest, "M")
		monthsstring := durs[0]
		if len(durs) >= 2 {
			rest = strings.Join(durs[1:], "")
		}
		months, err := strconv.Atoi(monthsstring)
		if err != nil {
			return err
		}
		date = date.AddDate(0, months*(-1), 0)
		parsed = true
	}
	if strings.Contains(rest, "d") {
		durs := strings.Split(rest, "d")
		daysstring := durs[0]
		if len(durs) >= 2 {
			rest = strings.Join(durs[1:], "")
		}
		days, err := strconv.Atoi(daysstring)
		if err != nil {
			return err
		}
		date = date.AddDate(0, 0, days*(-1))
		parsed = true
	}
	restdur := time.Duration(0)
	if len(rest) > 0 {
		dur, err := time.ParseDuration(rest)
		if err != nil {
			return err
		}
		restdur = dur
		parsed = true
	}

	if parsed {
		f.LastActivityDuration = time.Since(date)
		f.LastActivityDuration += restdur
	}

	return nil
}

func resolveToken(tokenString string, tokenFile string) (string, error) {
	if tokenString == "" && tokenFile == "" {
		return "", nil
	}
	if tokenString != "" {
		envstring := os.Getenv(tokenString)
		if envstring != "" {
			return envstring, nil
		}
		return tokenString, nil
	}

	if tokenFile != "" {
		data, err := os.ReadFile(tokenFile)
		if err != nil {
			return "", err
		}

		log.Info().
			Int("bytes", len(data)).
			Str("path", tokenFile).
			Msg("Read token file")

		tokenData := strings.NewReplacer("\r", "", "\n", "").Replace(string(data))

		return tokenData, nil
	}

	return "", fmt.Errorf("no token or tokenfile was specified in config when one was expected")
}

// Repo TODO.
type Repo struct {
	Name        string
	URL         string
	SSHURL      string
	Token       string
	Origin      GenRepo
	Owner       string
	Hoster      string
	Description string
	Issues      map[string]interface{}
	Private     bool
	NoTokenUser bool
}

// Site TODO.
type Site struct {
	URL  string
	User string
	Port int
}

// GithubDestination TODO
type GithubDestination struct {
	User         *github.User
	Organization *github.Organization
}

// GetHost TODO.
func GetHost(rawURL string) string {
	if endpoint, err := transport.NewEndpoint(rawURL); err == nil && endpoint.Host != "" {
		return endpoint.Host
	}

	if strings.Contains(rawURL, "http://") {
		rawURL = strings.Split(rawURL, "http://")[1]
	}

	if strings.Contains(rawURL, "https://") {
		rawURL = strings.Split(rawURL, "https://")[1]
	}

	if strings.Contains(rawURL, "/") {
		rawURL = strings.Split(rawURL, "/")[0]
	}

	return rawURL
}

// GetValues TODO.
func (s *Site) GetValues(rawURL string) error {
	if strings.HasPrefix(rawURL, "ssh://") {
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return err
		}

		if parsed.User != nil && parsed.User.Username() != "" {
			s.User = parsed.User.Username()
		} else {
			s.User = "git"
		}

		s.URL = parsed.Hostname()

		if portString := parsed.Port(); portString != "" {
			port, err := strconv.Atoi(portString)
			if err != nil {
				return err
			}

			s.Port = port
		} else {
			s.Port = 22
		}

		return nil
	}

	userPart, hostPart, ok := strings.Cut(rawURL, "@")
	if !ok || userPart == "" || hostPart == "" {
		return fmt.Errorf("invalid ssh url %q", rawURL)
	}
	s.User = userPart

	host, _, _ := strings.Cut(hostPart, ":")
	if host == "" {
		return fmt.Errorf("invalid ssh url %q: missing host", rawURL)
	}
	s.URL = host
	s.Port = 22

	return nil
}

var (
	// Red Render message with Red color.
	Red = color.FgRed.Render
	// Green Render message with Green color.
	Green = color.FgGreen.Render
	// Blue Render message with Blue color.
	Blue = color.FgBlue.Render
	// DotGitRx .git regexp.
	DotGitRx = regexp.MustCompile(`\.git$`)
)

// GetMap TODO.
func GetMap(excludes []string) map[string]bool {
	excludemap := make(map[string]bool)
	for _, exclude := range excludes {
		excludemap[exclude] = true
	}

	return excludemap
}

func statRemoteSSH(sshURL string, repo GenRepo) (string, transport.AuthMethod, error) {
	url := DotGitRx.ReplaceAllString(sshURL, ".wiki.git")

	if repo.SSHKey == "" {
		home := os.Getenv("HOME")
		repo.SSHKey = path.Join(home, ".ssh", "id_rsa")
	}

	auth, err := ssh.NewPublicKeysFromFile("git", repo.SSHKey, "")

	return url, auth, err
}

// StatRemote checks whether the wiki remote exists, resolving repo's token.
func StatRemote(remoteURL, sshURL string, repo GenRepo) bool {
	return StatRemoteWithToken(remoteURL, sshURL, repo.GetToken(), repo)
}

// StatRemoteWithToken checks whether the wiki remote exists using an already-resolved token.
func StatRemoteWithToken(remoteURL, sshURL, token string, repo GenRepo) bool {
	return StatRemoteWithGit(remoteURL, sshURL, token, repo, false)
}

// StatRemoteWithGit checks whether the wiki remote exists using either go-git
// or the system git binary when useGit is true.
func StatRemoteWithGit(remoteURL, sshURL, token string, repo GenRepo, useGit bool) bool {
	return StatRemoteWithTokenUser(remoteURL, sshURL, "x-access-token", token, repo, useGit)
}

// StatRemoteWithTokenUser checks whether the wiki remote exists using tokenUser
// as the HTTP basic-auth username when authenticating with token.
func StatRemoteWithTokenUser(remoteURL, sshURL, tokenUser, token string, repo GenRepo, useGit bool) bool {
	if tokenUser == "" {
		tokenUser = repo.Username
	}
	if tokenUser == "" {
		tokenUser = "x-access-token"
	}

	if useGit {
		var (
			wikiURL string
			cmdAuth *gitcmd.Auth
		)
		if repo.SSH {
			wikiURL = DotGitRx.ReplaceAllString(sshURL, ".wiki.git")
			if repo.SSHKey != "" {
				cmdAuth = &gitcmd.Auth{SSHKey: repo.SSHKey}
			}
		} else {
			wikiURL = DotGitRx.ReplaceAllString(remoteURL, ".wiki.git")
			if token != "" {
				cmdAuth = &gitcmd.Auth{
					Username: tokenUser,
					Password: token,
				}
			} else if repo.Username != "" && repo.Password != "" {
				cmdAuth = &gitcmd.Auth{
					Username: repo.Username,
					Password: repo.Password,
				}
			}
		}

		gitc, err := gitcmd.New()
		if err != nil {
			return false
		}

		out, err := gitc.LsRemote(wikiURL, cmdAuth)
		return err == nil && strings.TrimSpace(out) != ""
	}

	var (
		url  string
		auth transport.AuthMethod
		err  error
	)

	if repo.SSH {
		url, auth, err = statRemoteSSH(sshURL, repo)
		if err != nil {
			return false
		}
	} else {
		url = DotGitRx.ReplaceAllString(remoteURL, ".wiki.git")
		if token != "" {
			auth = &http.BasicAuth{
				Username: tokenUser,
				Password: token,
			}
		} else if repo.Username != "" && repo.Password != "" {
			auth = &http.BasicAuth{
				Username: repo.Username,
				Password: repo.Password,
			}
		}
	}

	remoteConfig := config.RemoteConfig{
		Name: "origin",
		URLs: []string{url},
	}

	_, err = git.NewRemote(nil, &remoteConfig).List(&git.ListOptions{Auth: auth})

	return err == nil
}

type S3Repo struct {
	Bucket           string  `yaml:"bucket"`
	Endpoint         string  `yaml:"endpoint"`
	UseStaticCreds   bool    `yaml:"use_static_creds"`
	AccessKey        string  `yaml:"accesskey"`
	SecretKey        string  `yaml:"secretkey"`
	Token            string  `yaml:"token"`
	Region           string  `yaml:"region"`
	UseSSL           bool    `yaml:"usessl"`
	Structured       bool    `yaml:"structured"`
	Zip              bool    `yaml:"zip"`
	StorageClass     string  `yaml:"storageclass"`
	DateCreateDir    bool    `yaml:"datecreatedir"`
	SrcRepoUrlTagKey *string `yaml:"src_repo_url_tag_key"`
	LFS              bool    `yaml:"lfs"`
}

func (s3 S3Repo) GetKey(accessString string) (string, error) {
	if accessString == "" {
		return "", fmt.Errorf("accesskey or secretkey are empty")
	}
	if accessString != "" {
		envstring := os.Getenv(accessString)
		if envstring != "" {
			return envstring, nil
		}
		return accessString, nil
	}

	return "", fmt.Errorf("accesskey or secretkey are empty")
}

type AzureBlob struct {
	Url              string `yaml:"url"`
	Container        string `yaml:"container"`
	UseCliCredential bool   `yaml:"useclicredential"`
	TenantId         string `yaml:"tenantid"`
	ClientId         string `yaml:"clientid"`
	ClientSecret     string `yaml:"clientsecret"`
	Structured       bool   `yaml:"structured"`
	Zip              bool   `yaml:"zip"`
	DateCreateDir    bool   `yaml:"datecreatedir"`
}

type WebDAVRepo struct {
	Url           string `yaml:"url"`
	Username      string `yaml:"username"`
	Password      string `yaml:"password"`
	Path          string `yaml:"path"`
	Structured    bool   `yaml:"structured"`
	Zip           bool   `yaml:"zip"`
	DateCreateDir bool   `yaml:"datecreatedir"`
}
