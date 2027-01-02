package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alecthomas/kong"
	"github.com/cooperspencer/gickup/azureblob"
	"github.com/cooperspencer/gickup/bitbucket"
	"github.com/cooperspencer/gickup/frg"
	"github.com/cooperspencer/gickup/gitea"
	"github.com/cooperspencer/gickup/gitee"
	"github.com/cooperspencer/gickup/github"
	"github.com/cooperspencer/gickup/gitlab"
	"github.com/cooperspencer/gickup/gogs"
	"github.com/cooperspencer/gickup/httpclient"
	"github.com/cooperspencer/gickup/local"
	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/metrics/apprise"
	"github.com/cooperspencer/gickup/metrics/gotify"
	"github.com/cooperspencer/gickup/metrics/heartbeat"
	"github.com/cooperspencer/gickup/metrics/ntfy"
	"github.com/cooperspencer/gickup/metrics/prometheus"
	"github.com/cooperspencer/gickup/onedev"
	"github.com/cooperspencer/gickup/opengist"
	"github.com/cooperspencer/gickup/radicle"
	"github.com/cooperspencer/gickup/s3"
	"github.com/cooperspencer/gickup/sourcehut"
	"github.com/cooperspencer/gickup/types"
	"github.com/cooperspencer/gickup/webdav"
	"github.com/cooperspencer/gickup/webui"
	"github.com/cooperspencer/gickup/whatever"
	"github.com/cooperspencer/gickup/zip"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/goccy/go-yaml"
	"github.com/google/go-cmp/cmp"
	"github.com/minio/minio-go/v7"
	"github.com/robfig/cron/v3"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

var cli struct {
	WebUI       string   `flag name:"webui" placeholder:"ADDR" help:"Start the web interface at this address, even without a configuration file (e.g. :8080; overrides webui.addr)."`
	Configfiles []string `arg name:"conf" help:"Path to the configfile. Use - to read the config from stdin." default:"conf.yml"`
	Version     bool     `flag name:"version" help:"Show version."`
	Dry         bool     `flag name:"dryrun" help:"Make a dry-run."`
	Debug       bool     `flag name:"debug" help:"Output debug messages"`
	Quiet       bool     `flag name:"quiet" help:"Output only warnings, errors, and fatal messages to stderr log output"`
	Silent      bool     `flag name:"silent" help:"Suppress all stderr log output"`
}

var version = "unknown"

func readConfigFileWithErr(configfile string) ([]*types.Conf, error) {
	conf := []*types.Conf{}
	cfgdata, err := openConfig(configfile)
	if err != nil {
		return nil, fmt.Errorf("cannot open config file from %s: %w", types.Red(configfile), err)
	}
	defer cfgdata.Close()

	dec := yaml.NewDecoder(cfgdata)

	i := 0
	for {
		var c types.Conf

		err = dec.Decode(&c)
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			if len(conf) > 0 {
				return nil, fmt.Errorf("an error occurred in the %d place of %s: %w", i, configfile, err)
			}
			return nil, err
		}

		if reflect.ValueOf(c).IsZero() {
			continue
		}

		expandConfigPaths(&c)

		if !reflect.ValueOf(c).IsZero() {
			if len(conf) > 0 {
				inheritMetrics(&c, conf[0])
			}
			conf = append(conf, &c)
			i++
		}
	}

	return conf, nil
}

func inheritMetrics(target, primary *types.Conf) {
	if len(target.Metrics.PushConfigs.Gotify) == 0 && len(target.Metrics.PushConfigs.Ntfy) == 0 && len(target.Metrics.PushConfigs.Apprise) == 0 {
		target.Metrics.PushConfigs = primary.Metrics.PushConfigs
	}
	if len(target.Metrics.Heartbeat.URLs) == 0 && len(target.Metrics.Heartbeat.FailureURLs) == 0 {
		target.Metrics.Heartbeat = primary.Metrics.Heartbeat
	}
}

func isWikiRepo(name string) bool {
	return strings.HasSuffix(name, ".wiki") || strings.HasSuffix(name, "-docs")
}

// openConfig opens the config at the given path. A path of "-" reads the
// config from stdin, so a script can generate it and pipe it in. Stdin is
// not closed, because the process still owns it.
func openConfig(configfile string) (io.ReadCloser, error) {
	if configfile == "-" {
		return io.NopCloser(os.Stdin), nil
	}

	return os.Open(filepath.Clean(configfile))
}

func readConfigFile(configfile string) []*types.Conf {
	conf, err := readConfigFileWithErr(configfile)
	if err != nil {
		log.Fatal().
			Str("stage", "readconfig").
			Str("file", configfile).
			Msg(err.Error())
	}

	return conf
}

func expandConfigPaths(c *types.Conf) {
	c.Log.FileLogging.Dir = substituteHomeForTildeInPath(c.Log.FileLogging.Dir)

	expandGenRepoPaths(c.Source.Gogs)
	expandGenRepoPaths(c.Source.Gitlab)
	expandGenRepoPaths(c.Source.Github)
	expandGenRepoPaths(c.Source.Gitea)
	expandGenRepoPaths(c.Source.Gitee)
	expandGenRepoPaths(c.Source.BitBucket)
	expandGenRepoPaths(c.Source.OneDev)
	expandGenRepoPaths(c.Source.Sourcehut)
	expandGenRepoPaths(c.Source.Opengist)
	expandGenRepoPaths(c.Source.FRG)
	expandGenRepoPaths(c.Source.Any)

	expandGenRepoPaths(c.Destination.Gitlab)
	expandGenRepoPaths(c.Destination.Github)
	expandGenRepoPaths(c.Destination.Gitea)
	expandGenRepoPaths(c.Destination.Gitee)
	expandGenRepoPaths(c.Destination.Gogs)
	expandGenRepoPaths(c.Destination.OneDev)
	expandGenRepoPaths(c.Destination.Sourcehut)
	expandGenRepoPaths(c.Destination.FRG)

	for i, local := range c.Destination.Local {
		c.Destination.Local[i].Path = substituteHomeForTildeInPath(local.Path)
	}
}

func expandGenRepoPaths(repos []types.GenRepo) {
	for i := range repos {
		repos[i].TokenFile = substituteHomeForTildeInPath(repos[i].TokenFile)
		repos[i].SSHKey = substituteHomeForTildeInPath(repos[i].SSHKey)
		repos[i].AppPrivateKeyFile = substituteHomeForTildeInPath(repos[i].AppPrivateKeyFile)
	}
}

func getUserHome() (string, error) {
	usr, err := user.Current()
	if err != nil {
		return "", err
	}

	return usr.HomeDir, nil
}

func substituteHomeForTildeInPath(path string) string {
	if !strings.HasPrefix(path, "~") {
		return path
	}

	if path == "~" {
		userHome, err := getUserHome()
		if err != nil {
			log.Fatal().
				Str("stage", "local ~ substitution").
				Str("path", path).
				Msg(err.Error())
		} else {
			return userHome
		}
	}

	if strings.HasPrefix(path, "~/") {
		userHome, err := getUserHome()
		if err != nil {
			log.Fatal().
				Str("stage", "local ~/ substitution").
				Str("path", path).
				Msg(err.Error())
		} else {
			return filepath.Join(userHome, path[2:])
		}
	}
	// in whatever other strange case
	return path
}

func tempClone(repo types.Repo, tempdir string, useGit bool) (*git.Repository, error) {
	if useGit {
		return nil, local.TempCloneWithGit(repo, tempdir)
	}

	return local.TempClone(repo, tempdir)
}

func tempCloneBare(repo types.Repo, tempdir string, useGit, zipped bool) error {
	if useGit {
		return local.TempCloneBareWithGit(repo, tempdir, zipped)
	}

	_, err := local.TempCloneBare(repo, tempdir, zipped)
	return err
}

func createRemotePush(repo *git.Repository, repoPath string, destination types.GenRepo, url, token string, lfs, useGit bool) error {
	if useGit {
		return local.CreateRemotePushWithGit(repoPath, destination, url, token, lfs)
	}

	return local.CreateRemotePush(repo, destination, url, token, lfs)
}

func backup(repos []types.Repo, conf *types.Conf) {
	checkedPaths := map[string]bool{}
	currentDateDir := time.Now().Format("2006-01-02") + "/"

	if len(repos) > 0 && conf.Destination.Count() == 0 {
		log.Warn().Str("stage", "backup").Msg("No destinations configured!")
	}

	for _, r := range repos {
		log.Info().
			Str("stage", "backup").
			Msgf("starting backup for %s", r.URL)

		for _, d := range conf.Destination.Local {
			if !checkedPaths[d.Path] {
				_, err := filepath.Abs(d.Path)
				if err != nil {
					log.Fatal().
						Str("stage", "locally").
						Str("path", d.Path).
						Msg(err.Error())
				}

				checkedPaths[d.Path] = true
			}

			repotime := time.Now()
			status := 0
			d.GitCMD = d.GitCMD || conf.GitCMD
			if local.Locally(r, d, cli.Dry) {
				prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "local", d.Path).Set(time.Since(repotime).Seconds())
				status = 1
			}

			prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "local", d.Path).Set(float64(status))
			prometheus.DestinationBackupsComplete.WithLabelValues("local").Inc()
			webui.Global.Record(webui.BackupEntry{
				Timestamp:  repotime,
				RepoName:   r.Name,
				RepoURL:    r.URL,
				Owner:      r.Owner,
				Hoster:     r.Hoster,
				DestType:   "local",
				DestAddr:   d.Path,
				Status:     webui.StatusFromInt(status),
				DurationMs: time.Since(repotime).Milliseconds(),
			})
		}

		for _, d := range conf.Destination.S3 {
			repotime := time.Now()
			status := 0

			logOp := "pushing"
			if d.Zip {
				logOp = "zipping and pushing"
			}
			log.Info().
				Str("stage", "s3").
				Str("url", d.Endpoint).
				Msgf("%s %s to %s", logOp, types.Blue(r.Name), d.Bucket)

			if !cli.Dry {
				func() {
					tempname := fmt.Sprintf("s3-%x", repotime)
					tempdir, err := os.MkdirTemp(os.TempDir(), tempname)
					if err != nil {
						log.Error().
							Str("stage", "tempclone").
							Str("url", r.URL).
							Msg(err.Error())
						return
					}
					defer os.RemoveAll(tempdir)

					repoCopy := r
					repoName := repoCopy.Name
					if d.Structured {
						repoName = path.Join(repoCopy.Hoster, repoCopy.Owner, repoName)
					}

					if d.DateCreateDir {
						repoName = currentDateDir + repoName
					}

					repoCopy.Name = repoName
					repoCopy.Origin.LFS = d.LFS
					tempClonePath := path.Join(tempdir, repoName)
					err = tempCloneBare(repoCopy, tempClonePath, conf.GitCMD, d.Zip)
					if err != nil {
						switch {
						case errors.Is(err, git.NoErrAlreadyUpToDate):
							log.Info().
								Str("stage", "s3").
								Str("url", r.URL).
								Msg(err.Error())
						case errors.Is(err, transport.ErrEmptyRemoteRepository):
							log.Warn().
								Str("repo", repoName).
								Msgf("%s - Skipping backup", err.Error())
							return
						default:
							log.Error().
								Str("stage", "tempclone").
								Str("url", r.URL).
								Str("git", "clone").
								Msg(err.Error())
							return
						}
					}

					if d.UseStaticCreds {
						// Check if environment variables are used for accesskey and secretkey
						d.AccessKey, err = d.GetKey(d.AccessKey)
						if err != nil {
							log.Error().Str("stage", "s3").Str("endpoint", d.Endpoint).Str("bucket", d.Bucket).Msg(err.Error())
							return
						}
						d.SecretKey, err = d.GetKey(d.SecretKey)
						if err != nil {
							log.Error().Str("stage", "s3").Str("endpoint", d.Endpoint).Str("bucket", d.Bucket).Msg(err.Error())
							return
						}
						if d.Token != "" {
							d.Token, err = d.GetKey(d.Token)
							if err != nil {
								log.Error().Str("stage", "s3").Str("endpoint", d.Endpoint).Str("bucket", d.Bucket).Msg(err.Error())
								return
							}
						}
					}

					if d.Zip {
						log.Info().
							Msgf("zipping %s", types.Green(repoName))
						err := zip.Zip(tempClonePath, []string{tempClonePath})
						if err != nil {
							log.Error().
								Str("stage", "zip").
								Str("url", r.URL).
								Str("repo", repoName).
								Msg(err.Error())
							log.Error().Msgf("Skipping backup of %s due to error while zipping", repoName)
							return
						}
					}
					s3opts := &minio.PutObjectOptions{
						StorageClass: d.StorageClass,
					}
					if d.SrcRepoUrlTagKey != nil {
						s3opts.UserTags = map[string]string{
							*d.SrcRepoUrlTagKey: r.URL,
						}
					}
					err = s3.UploadDirToS3(tempdir, d, s3opts)
					if err != nil {
						log.Error().Str("stage", "s3").Str("endpoint", d.Endpoint).Str("bucket", d.Bucket).Msg(err.Error())
						return
					}
					err = s3.DeleteObjectsNotInRepo(tempdir, repoName, d)
					if err != nil {
						log.Error().Str("stage", "s3").Str("endpoint", d.Endpoint).Str("bucket", d.Bucket).Msg(err.Error())
						return
					}
					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "s3", d.Endpoint).Set(time.Since(repotime).Seconds())
					status = 1
				}()

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "s3", d.Endpoint).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("s3").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "s3",
					DestAddr:   d.Endpoint,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		for _, d := range conf.Destination.AzureBlob {
			repotime := time.Now()
			status := 0

			azureblobclient, err := azureblob.NewAzureBlobClient(d)
			if err != nil {
				log.Error().
					Str("stage", "init").
					Msg(err.Error())
				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "azureblob", d.Container).Set(0)
				prometheus.DestinationBackupsComplete.WithLabelValues("azureblob").Inc()
				if !cli.Dry {
					webui.Global.Record(webui.BackupEntry{
						Timestamp:  repotime,
						RepoName:   r.Name,
						RepoURL:    r.URL,
						Owner:      r.Owner,
						Hoster:     r.Hoster,
						DestType:   "azureblob",
						DestAddr:   d.Container,
						Status:     webui.StatusFromInt(status),
						DurationMs: time.Since(repotime).Milliseconds(),
					})
				}
				continue
			}

			logOp := "uploading"
			if d.Zip {
				logOp = "zipping and uploading"
			}
			log.Info().
				Str("stage", "azureblob").
				Msgf("%s %s to blob container %s", logOp, types.Blue(r.Name), d.Container)

			if !cli.Dry {
				func() {
					tempname := fmt.Sprintf("azureblob-%x", repotime)
					tempdir, err := os.MkdirTemp(os.TempDir(), tempname)
					if err != nil {
						log.Error().
							Str("stage", "tempclone").
							Msg(err.Error())
						return
					}
					defer os.RemoveAll(tempdir)

					repoCopy := r
					repoName := repoCopy.Name
					if d.Structured {
						repoName = path.Join(repoCopy.Hoster, repoCopy.Owner, repoName)
					}

					if d.DateCreateDir {
						repoName = currentDateDir + repoName
					}

					repoCopy.Name = repoName
					tempClonePath := path.Join(tempdir, repoName)
					err = tempCloneBare(repoCopy, tempClonePath, conf.GitCMD, d.Zip)
					if err != nil {
						switch {
						case errors.Is(err, git.NoErrAlreadyUpToDate):
							log.Info().
								Str("stage", "azureblob").
								Msg(err.Error())
						case errors.Is(err, transport.ErrEmptyRemoteRepository):
							log.Warn().
								Str("repo", repoName).
								Msgf("%s - Skipping backup", err.Error())
							return
						default:
							log.Error().
								Str("stage", "tempclone").
								Str("git", "clone").
								Msg(err.Error())
							return
						}
					}

					if d.Zip {
						log.Info().
							Msgf("zipping %s", types.Green(repoName))
						err := zip.Zip(tempClonePath, []string{tempClonePath})
						if err != nil {
							log.Error().
								Str("stage", "zip").
								Str("repo", repoName).
								Msg(err.Error())
							log.Error().Msgf("Skipping backup of %s due to error while zipping", repoName)
							return
						}
					}
					err = azureblob.UploadDirToBlobStorage(tempdir, d, azureblobclient)
					if err != nil {
						log.Error().Str("stage", "azureblob").Str("container", d.Container).Msg(err.Error())
						return
					}
					err = azureblob.DeleteObjectsNotInRepo(tempdir, repoName, d, azureblobclient)
					if err != nil {
						log.Error().Str("stage", "azureblob").Str("container", d.Container).Msg(err.Error())
						return
					}
					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "azureblob", d.Container).Set(time.Since(repotime).Seconds())
					status = 1
				}()

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "azureblob", d.Container).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("azureblob").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "azureblob",
					DestAddr:   d.Container,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		for _, d := range conf.Destination.WebDAV {
			repotime := time.Now()
			status := 0

			logOp := "uploading"
			if d.Zip {
				logOp = "zipping and uploading"
			}
			log.Info().
				Str("stage", "webdav").
				Str("url", d.Url).
				Msgf("%s %s to %s", logOp, types.Blue(r.Name), d.Url)

			if !cli.Dry {
				func() {
					tempname := fmt.Sprintf("webdav-%x", repotime)
					tempdir, err := os.MkdirTemp(os.TempDir(), tempname)
					if err != nil {
						log.Error().
							Str("stage", "tempclone").
							Str("url", r.URL).
							Msg(err.Error())
						return
					}
					defer os.RemoveAll(tempdir)

					repoCopy := r
					repoName := repoCopy.Name
					if d.Structured {
						repoName = path.Join(repoCopy.Hoster, repoCopy.Owner, repoName)
					}

					if d.DateCreateDir {
						repoName = currentDateDir + repoName
					}

					repoCopy.Name = repoName
					tempClonePath := path.Join(tempdir, repoName)
					err = tempCloneBare(repoCopy, tempClonePath, conf.GitCMD, d.Zip)
					if err != nil {
						switch {
						case errors.Is(err, git.NoErrAlreadyUpToDate):
							log.Info().
								Str("stage", "webdav").
								Msg(err.Error())
						case errors.Is(err, transport.ErrEmptyRemoteRepository):
							log.Warn().
								Str("repo", repoName).
								Msgf("%s - Skipping backup", err.Error())
							return
						default:
							log.Error().
								Str("stage", "tempclone").
								Str("git", "clone").
								Msg(err.Error())
							return
						}
					}

					if d.Zip {
						log.Info().
							Msgf("zipping %s", types.Green(repoName))
						err := zip.Zip(tempClonePath, []string{tempClonePath})
						if err != nil {
							log.Error().
								Str("stage", "zip").
								Str("repo", repoName).
								Msg(err.Error())
							log.Error().Msgf("Skipping backup of %s due to error while zipping", repoName)
							return
						}
					}
					err = webdav.UploadDirToWebDAV(tempdir, d)
					if err != nil {
						log.Error().Str("stage", "webdav").Str("url", d.Url).Msg(err.Error())
						return
					}
					err = webdav.DeleteObjectsNotInRepo(tempdir, repoName, d)
					if err != nil {
						log.Error().Str("stage", "webdav").Str("url", d.Url).Msg(err.Error())
						return
					}
					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "webdav", d.Url).Set(time.Since(repotime).Seconds())
					status = 1
				}()

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "webdav", d.Url).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("webdav").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "webdav",
					DestAddr:   d.Url,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		for _, d := range conf.Destination.Gitea {
			if d.MirrorInterval != "" {
				log.Warn().
					Str("stage", "gitea").
					Str("url", d.URL).
					Msg("mirrorinterval is deprecated and will be removed in one of the next releases. please move it under the mirror parameter.")
			}
			if !isWikiRepo(r.Name) {
				repotime := time.Now()
				status := 0
				if d.Mirror.Enabled {
					log.Info().
						Str("stage", "gitea").
						Str("url", d.URL).
						Msgf("mirroring %s to %s", types.Blue(r.Name), d.URL)

					if !cli.Dry {
						func() {
							tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("gitea-%x", repotime))
							if err != nil {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}
							defer os.RemoveAll(tempdir)

							temprepo, err := tempClone(r, tempdir, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "gitea").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "tempclone").
										Str("url", r.URL).
										Str("git", "clone").
										Msg(err.Error())
									return
								}
							}

							cloneurl, err := gitea.GetOrCreate(d, r)
							if err != nil {
								log.Error().
									Str("stage", "gitea").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}

							err = createRemotePush(temprepo, tempdir, d, cloneurl, d.GetToken(), r.Origin.LFS, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "gitea").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "gitea").
										Str("url", r.URL).
										Str("git", "push").
										Msg(err.Error())
									return
								}
							}

							prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitea", d.URL).Set(time.Since(repotime).Seconds())
							status = 1
						}()
					}
				} else if gitea.Backup(r, d, cli.Dry) {
					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitea", d.URL).Set(time.Since(repotime).Seconds())
					status = 1
				}

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitea", d.URL).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("gitea").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "gitea",
					DestAddr:   d.URL,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		for _, d := range conf.Destination.Gitee {
			if !isWikiRepo(r.Name) {
				if d.URL == "" {
					d.URL = gitee.DefaultURL
				}

				repotime := time.Now()
				status := 0
				log.Info().
					Str("stage", "gitee").
					Str("url", d.URL).
					Msgf("mirroring %s to %s", types.Blue(r.Name), d.URL)

				if !cli.Dry {
					func() {
						tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("gitee-%x", repotime))
						if err != nil {
							log.Error().
								Str("stage", "tempclone").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}
						defer os.RemoveAll(tempdir)

						temprepo, err := tempClone(r, tempdir, conf.GitCMD)
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "gitee").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Str("git", "clone").
									Msg(err.Error())
								return
							}
						}

						cloneurl, login, err := gitee.GetOrCreate(d, r)
						if err != nil {
							log.Error().
								Str("stage", "gitee").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}

						if d.SSH {
							err = createRemotePush(temprepo, tempdir, d, cloneurl, d.GetToken(), r.Origin.LFS, conf.GitCMD)
						} else {
							err = gitee.PushHTTPS(temprepo, tempdir, d, cloneurl, login, d.GetToken(), r.Origin.LFS, conf.GitCMD)
						}
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "gitee").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "gitee").
									Str("url", r.URL).
									Str("git", "push").
									Msg(err.Error())
								return
							}
						}

						if err = gitee.Publish(d, r); err != nil {
							log.Error().
								Str("stage", "gitee").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}

						prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitee", d.URL).Set(time.Since(repotime).Seconds())
						status = 1
					}()
				}

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitee", d.URL).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("gitee").Inc()
			}
		}

		for _, d := range conf.Destination.Gogs {
			if !isWikiRepo(r.Name) {
				repotime := time.Now()
				status := 0
				if d.Mirror.Enabled {
					log.Info().
						Str("stage", "gogs").
						Str("url", d.URL).
						Msgf("mirroring %s to %s", types.Blue(r.Name), d.URL)

					if !cli.Dry {
						func() {
							tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("gogs-%x", repotime))
							if err != nil {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}
							defer os.RemoveAll(tempdir)

							temprepo, err := tempClone(r, tempdir, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "gogs").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "tempclone").
										Str("url", r.URL).
										Str("git", "clone").
										Msg(err.Error())
									return
								}
							}

							cloneurl, err := gogs.GetOrCreate(d, r)
							if err != nil {
								log.Error().
									Str("stage", "gogs").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}

							err = createRemotePush(temprepo, tempdir, d, cloneurl, d.GetToken(), r.Origin.LFS, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "gogs").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "gogs").
										Str("url", r.URL).
										Str("git", "push").
										Msg(err.Error())
									return
								}
							}

							prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "gogs", d.URL).Set(time.Since(repotime).Seconds())
							status = 1
						}()
					}
				} else if gogs.Backup(r, d, cli.Dry) {
					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "gogs", d.URL).Set(time.Since(repotime).Seconds())
					status = 1
				}

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "gogs", d.URL).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("gogs").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "gogs",
					DestAddr:   d.URL,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		for _, d := range conf.Destination.Gitlab {
			if !isWikiRepo(r.Name) {
				if d.URL == "" {
					d.URL = "https://gitlab.com"
				}

				repotime := time.Now()
				status := 0
				if d.Mirror.Enabled {
					log.Info().
						Str("stage", "gitlab").
						Str("url", d.URL).
						Msgf("mirroring %s to %s", types.Blue(r.Name), d.URL)

					if !cli.Dry {
						func() {
							tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("gitlab-%x", repotime))
							if err != nil {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}
							defer os.RemoveAll(tempdir)

							temprepo, err := tempClone(r, tempdir, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "gitlab").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "tempclone").
										Str("url", r.URL).
										Str("git", "clone").
										Msg(err.Error())
									return
								}
							}

							cloneurl, err := gitlab.GetOrCreate(d, r)
							if err != nil {
								log.Error().
									Str("stage", "gitlab").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}

							err = createRemotePush(temprepo, tempdir, d, cloneurl, d.GetToken(), r.Origin.LFS, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "gitlab").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "gitlab").
										Str("url", r.URL).
										Str("git", "push").
										Msg(err.Error())
									return
								}
							}

							prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitlab", d.URL).Set(time.Since(repotime).Seconds())
							status = 1
						}()
					}
				} else if gitlab.Backup(r, d, cli.Dry) {
					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitlab", d.URL).Set(time.Since(repotime).Seconds())
					status = 1
				}

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "gitlab", d.URL).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("gitlab").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "gitlab",
					DestAddr:   d.URL,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		for _, d := range conf.Destination.Github {
			if !isWikiRepo(r.Name) {
				repotime := time.Now()
				status := 0
				destURL := d.URL
				if destURL == "" {
					destURL = "https://github.com"
				}

				log.Info().
					Str("stage", "github").
					Str("url", destURL).
					Msgf("mirroring %s to %s", types.Blue(r.Name), destURL)

				if !cli.Dry {
					func() {
						tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("github-%x", repotime))
						if err != nil {
							log.Error().
								Str("stage", "tempclone").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}
						defer os.RemoveAll(tempdir)

						temprepo, err := tempClone(r, tempdir, conf.GitCMD)
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "github").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Str("git", "clone").
									Msg(err.Error())
								return
							}
						}

						cloneurl, destinationtoken, err := github.GetOrCreate(d, r)
						if err != nil {
							log.Error().
								Str("stage", "github").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}

						err = createRemotePush(temprepo, tempdir, d, cloneurl, destinationtoken, r.Origin.LFS, conf.GitCMD)
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "github").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "github").
									Str("url", r.URL).
									Str("git", "push").
									Msg(err.Error())
								return
							}
						}

						prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "github", destURL).Set(time.Since(repotime).Seconds())
						status = 1
					}()

					prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "github", destURL).Set(float64(status))
					prometheus.DestinationBackupsComplete.WithLabelValues("github").Inc()
					webui.Global.Record(webui.BackupEntry{
						Timestamp:  repotime,
						RepoName:   r.Name,
						RepoURL:    r.URL,
						Owner:      r.Owner,
						Hoster:     r.Hoster,
						DestType:   "github",
						DestAddr:   destURL,
						Status:     webui.StatusFromInt(status),
						DurationMs: time.Since(repotime).Milliseconds(),
					})
				}
			}
		}

		for _, d := range conf.Destination.OneDev {
			if !isWikiRepo(r.Name) {
				repotime := time.Now()
				status := 0
				if d.URL == "" {
					d.URL = "https://code.onedev.io/"
				}

				log.Info().
					Str("stage", "onedev").
					Str("url", d.URL).
					Msgf("mirroring %s to %s", types.Blue(r.Name), d.URL)

				if !cli.Dry {
					func() {
						tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("onedev-%x", repotime))
						if err != nil {
							log.Error().
								Str("stage", "tempclone").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}
						defer os.RemoveAll(tempdir)

						temprepo, err := tempClone(r, tempdir, conf.GitCMD)
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "onedev").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}
						}

						cloneurl, err := onedev.GetOrCreate(d, r)
						if err != nil {
							log.Error().
								Str("stage", "onedev").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}

						err = createRemotePush(temprepo, tempdir, d, cloneurl, d.GetToken(), r.Origin.LFS, conf.GitCMD)
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "onedev").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "onedev").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}
						}

						prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "onedev", d.URL).Set(time.Since(repotime).Seconds())
						status = 1
					}()

					prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "onedev", d.URL).Set(float64(status))
					prometheus.DestinationBackupsComplete.WithLabelValues("onedev").Inc()
					webui.Global.Record(webui.BackupEntry{
						Timestamp:  repotime,
						RepoName:   r.Name,
						RepoURL:    r.URL,
						Owner:      r.Owner,
						Hoster:     r.Hoster,
						DestType:   "onedev",
						DestAddr:   d.URL,
						Status:     webui.StatusFromInt(status),
						DurationMs: time.Since(repotime).Milliseconds(),
					})
				}
			}
		}

		for _, d := range conf.Destination.Sourcehut {
			if !isWikiRepo(r.Name) {
				repotime := time.Now()
				status := 0
				d.SSH = true
				if d.URL == "" {
					d.URL = "https://git.sr.ht"
				}

				log.Info().
					Str("stage", "sourcehut").
					Str("url", d.URL).
					Msgf("mirroring %s to %s", types.Blue(r.Name), d.URL)

				if !cli.Dry {
					func() {
						tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("sourcehut-%x", repotime))
						if err != nil {
							log.Error().
								Str("stage", "tempclone").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}
						defer os.RemoveAll(tempdir)

						temprepo, err := tempClone(r, tempdir, conf.GitCMD)
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "sourcehut").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}
						}

						cloneurl, err := sourcehut.GetOrCreate(d, r)
						if err != nil {
							log.Error().
								Str("stage", "sourcehut").
								Str("url", r.URL).
								Msg(err.Error())
							return
						}

						err = createRemotePush(temprepo, tempdir, d, cloneurl, d.GetToken(), r.Origin.LFS, conf.GitCMD)
						if err != nil {
							if errors.Is(err, git.NoErrAlreadyUpToDate) {
								log.Info().
									Str("stage", "sourcehut").
									Str("url", r.URL).
									Msg(err.Error())
							} else {
								log.Error().
									Str("stage", "sourcehut").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}
						}

						prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "sourcehut", d.URL).Set(time.Since(repotime).Seconds())
						status = 1
					}()

					prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "sourcehut", d.URL).Set(float64(status))
					prometheus.DestinationBackupsComplete.WithLabelValues("sourcehut").Inc()
					webui.Global.Record(webui.BackupEntry{
						Timestamp:  repotime,
						RepoName:   r.Name,
						RepoURL:    r.URL,
						Owner:      r.Owner,
						Hoster:     r.Hoster,
						DestType:   "sourcehut",
						DestAddr:   d.URL,
						Status:     webui.StatusFromInt(status),
						DurationMs: time.Since(repotime).Milliseconds(),
					})
				}
			}
		}

		for _, d := range conf.Destination.FRG {
			if d.MirrorInterval != "" {
				log.Warn().
					Str("stage", "frg").
					Str("url", d.URL).
					Msg("mirrorinterval is deprecated and will be removed in one of the next releases. please move it under the mirror parameter.")
			}
			if !isWikiRepo(r.Name) {
				repotime := time.Now()
				status := 0
				if d.Mirror.Enabled {
					log.Info().
						Str("stage", "frg").
						Str("url", d.URL).
						Msgf("mirroring %s to %s", types.Blue(r.Name), d.URL)

					if !cli.Dry {
						func() {
							tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("frg-%x", repotime))
							if err != nil {
								log.Error().
									Str("stage", "tempclone").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}

							defer os.RemoveAll(tempdir)
							repoCopy := r
							repoCopy.Origin.LFS = r.Origin.LFS || d.LFS
							temprepo, err := tempClone(repoCopy, tempdir, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "frg").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "tempclone").
										Str("url", r.URL).
										Str("git", "clone").
										Msg(err.Error())
									return
								}
							}

							cloneurl, err := frg.GetOrCreate(d, repoCopy)
							if err != nil {
								log.Error().
									Str("stage", "frg").
									Str("url", r.URL).
									Msg(err.Error())
								return
							}

							err = createRemotePush(temprepo, tempdir, d, cloneurl, d.GetToken(), repoCopy.Origin.LFS, conf.GitCMD)
							if err != nil {
								if errors.Is(err, git.NoErrAlreadyUpToDate) {
									log.Info().
										Str("stage", "frg").
										Str("url", r.URL).
										Msg(err.Error())
								} else {
									log.Error().
										Str("stage", "frg").
										Str("url", r.URL).
										Str("git", "push").
										Msg(err.Error())
									return
								}
							}

							prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "frg", d.URL).Set(time.Since(repotime).Seconds())
							status = 1
						}()
					}
				} else if frg.Backup(r, d, cli.Dry) {
					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "frg", d.URL).Set(time.Since(repotime).Seconds())
					status = 1
				}

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "frg", d.URL).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("frg").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "frg",
					DestAddr:   d.URL,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		for _, d := range conf.Destination.Radicle {
			repotime := time.Now()
			status := 0

			radhome, _ := radicle.Home()

			log.Info().
				Str("stage", "radicle").
				Str("home", radhome).
				Msgf("mirroring %s to %s", types.Blue(r.Name), radhome)

			if !cli.Dry {
				func() {
					tempdir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("radicle-%x", repotime))
					if err != nil {
						log.Error().
							Str("stage", "tempclone").
							Str("url", r.URL).
							Msg(err.Error())
						return
					}

					defer os.RemoveAll(tempdir)
					_, err = tempClone(r, tempdir, conf.GitCMD)
					if err != nil {
						if errors.Is(err, git.NoErrAlreadyUpToDate) {
							log.Info().
								Str("stage", "radicle").
								Str("url", r.URL).
								Msg(err.Error())
						} else {
							log.Error().
								Str("stage", "tempclone").
								Str("url", r.URL).
								Str("git", "clone").
								Msg(err.Error())
							return
						}
					}

					rid, err := radicle.Mirror(r, d, tempdir)
					if err != nil {
						log.Error().
							Str("stage", "radicle").
							Str("url", r.URL).
							Msg(err.Error())
						return
					}

					log.Info().
						Str("stage", "radicle").
						Str("rid", fmt.Sprintf("rad:%s", rid)).
						Msgf("mirrored %s", types.Green(r.Name))

					prometheus.RepoTime.WithLabelValues(r.Hoster, r.Name, r.Owner, "radicle", radhome).Set(time.Since(repotime).Seconds())
					status = 1
				}()

				prometheus.RepoSuccess.WithLabelValues(r.Hoster, r.Name, r.Owner, "radicle", radhome).Set(float64(status))
				prometheus.DestinationBackupsComplete.WithLabelValues("radicle").Inc()
				webui.Global.Record(webui.BackupEntry{
					Timestamp:  repotime,
					RepoName:   r.Name,
					RepoURL:    r.URL,
					Owner:      r.Owner,
					Hoster:     r.Hoster,
					DestType:   "radicle",
					DestAddr:   radhome,
					Status:     webui.StatusFromInt(status),
					DurationMs: time.Since(repotime).Milliseconds(),
				})
			}
		}

		prometheus.SourceBackupsComplete.WithLabelValues(r.Name).Inc()
	}
}

func runBackup(conf *types.Conf, num int) {
	webui.Global.BeginRun()
	defer webui.Global.EndRun()
	log.Info().Msg("Backup run starting")

	startErrors := logger.GetErrorCount()
	numstring := strconv.Itoa(num)

	startTime := time.Now()

	prometheus.JobsStarted.Inc()

	radicle.ResetPayloadCache()
	httpclient.ApplyGickupUserAgent()

	// Github
	repos, ran := github.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("github", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	// Gitea
	repos, ran = gitea.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("gitea", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	// Gitee
	repos, ran = gitee.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("gitee", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	// Gogs
	repos, ran = gogs.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("gogs", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	// Gitlab
	repos, ran = gitlab.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("gitlab", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	repos, ran = bitbucket.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("bitbucket", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	repos, ran = whatever.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("whatever", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	repos, ran = onedev.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("onedev", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	repos, ran = sourcehut.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("sourcehut", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	repos, ran = opengist.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("opengist", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	repos, ran = frg.Get(conf)
	if ran {
		prometheus.CountReposDiscovered.WithLabelValues("frg", numstring).Set(float64(len(repos)))
	}
	backup(repos, conf)

	endTime := time.Now()
	duration := endTime.Sub(startTime)

	prometheus.JobsComplete.Inc()
	prometheus.JobDuration.Observe(duration.Seconds())

	success := logger.GetErrorCount() == startErrors
	exitCode := logger.GetExitCode()

	title := "Backup done"
	msg := fmt.Sprintf("backup took %v", duration)
	if !success {
		title = "Backup failed"
		msg = fmt.Sprintf("backup took %v, check the logs for errors", duration)
	}

	if len(conf.Metrics.Heartbeat.URLs) > 0 || len(conf.Metrics.Heartbeat.FailureURLs) > 0 {
		heartbeat.Send(conf.Metrics.Heartbeat, success)
	}

	if len(conf.Metrics.PushConfigs.Ntfy) > 0 {
		for _, pusher := range conf.Metrics.PushConfigs.Ntfy {
			resolved := *pusher
			resolved.ResolveToken()
			err := ntfy.Notify(title, msg, resolved)
			if err != nil {
				log.Warn().Str("push", "ntfy").Err(err).Msg("couldn't send message")
			}
		}
	}

	if len(conf.Metrics.PushConfigs.Gotify) > 0 {
		for _, pusher := range conf.Metrics.PushConfigs.Gotify {
			resolved := *pusher
			resolved.ResolveToken()
			err := gotify.Notify(title, msg, resolved)
			if err != nil {
				log.Warn().Str("push", "gotify").Err(err).Msg("couldn't send message")
			}
		}
	}

	if len(conf.Metrics.PushConfigs.Apprise) > 0 {
		for _, pusher := range conf.Metrics.PushConfigs.Apprise {
			err := apprise.Notify(title, msg, *pusher)
			if err != nil {
				log.Warn().Str("push", "apprise").Err(err).Msg("couldn't send message")
			}
		}
	}

	if !success {
		log.Warn().Msgf("Encountered at least one error during the run. Check the logs. Exiting with status=%d", exitCode)
	}

	log.Info().
		Str("duration", duration.String()).
		Msg("Backup run complete")

	if conf.HasValidCronSpec() {
		logNextRun(conf)
	}
}

func playsForever(c *cron.Cron, conffiles []string, confs []*types.Conf) bool {
	for {
		checkconfigs := []*types.Conf{}
		readFailed := false
		for _, f := range conffiles {
			parsed, err := readConfigFileWithErr(f)
			if errors.Is(err, os.ErrNotExist) && cli.WebUI != "" {
				continue
			}
			if err != nil {
				log.Error().
					Str("stage", "readconfig").
					Str("file", f).
					Msg(err.Error())
				readFailed = true
				break
			}
			checkconfigs = append(checkconfigs, parsed...)
		}

		if readFailed || (len(checkconfigs) == 0 && cli.WebUI == "") {
			if !readFailed {
				log.Warn().Str("stage", "readconfig").Msg("config reload produced no valid configurations; keeping previous config")
			}
			time.Sleep(5 * time.Second)
			continue
		}

		inheritConfigValues(checkconfigs)

		if !cmp.Equal(confs, checkconfigs) {
			log.Info().Msg("config changed")
			log.Debug().Msg(cmp.Diff(confs, checkconfigs))
			if c != nil {
				for _, entry := range c.Entries() {
					c.Remove(entry.ID)
				}
				c.Stop()
			}
			return true
		}

		time.Sleep(5 * time.Second)
	}
}

func inheritConfigValues(confs []*types.Conf) {
	if len(confs) == 0 {
		return
	}

	for i := 1; i < len(confs); i++ {
		inheritMetrics(confs[i], confs[0])
	}

	if confs[0].HasValidCronSpec() {
		for num, config := range confs {
			if !config.HasValidCronSpec() {
				confs[num].Cron = confs[0].Cron
			}
		}
	}

	if confs[0].GitCMD {
		for num := range confs {
			confs[num].GitCMD = true
		}
	}
}

func main() {
	timeformat := "2006-01-02T15:04:05Z07:00"

	if len(os.Getenv("GICKUP_TIME_FORMAT")) > 0 {
		timeformat = os.Getenv("GICKUP_TIME_FORMAT")
	}

	log.Logger = log.Output(zerolog.ConsoleWriter{
		Out:        os.Stderr,
		TimeFormat: timeformat,
	})

	kong.Parse(&cli, kong.Name("gickup"),
		kong.Description("a tool to backup all your favorite repos"))

	if cli.Version {
		fmt.Println(version)

		return
	}

	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	stderrLevel := zerolog.InfoLevel
	if cli.Quiet {
		stderrLevel = zerolog.WarnLevel
	}

	if cli.Debug {
		zerolog.SetGlobalLevel(zerolog.DebugLevel)
		stderrLevel = zerolog.DebugLevel
	}

	if cli.Silent {
		log.Logger = log.Output(io.Discard)
	} else if cli.Quiet {
		log.Logger = log.Output(&zerolog.FilteredLevelWriter{
			Writer: zerolog.LevelWriterAdapter{Writer: zerolog.ConsoleWriter{
				Out:        os.Stderr,
				TimeFormat: timeformat,
			}},
			Level: stderrLevel,
		})
	}

	if cli.Dry {
		log.Info().
			Str("dry", "true").
			Msgf("this is a %s", types.Blue("dry run"))
	}

	var webuiOnce sync.Once
	var webuiAddr string
	if cli.WebUI != "" {
		webuiAddr = cli.WebUI
	}

	var lastLogConf types.Logging
	loggerConfigured := false
	init := true
	for {
		reload := false
		confs := []*types.Conf{}
		confNames := []string{}
		for i, f := range cli.Configfiles {
			log.Info().Str("file", f).
				Msgf("Reading %s", types.Green(f))
			absf := f
			if f != "-" {
				var err error
				absf, err = filepath.Abs(f)
				if err != nil {
					log.Panic().Err(err).Msgf("there is an issue with %s", f)
				}
			}
			cli.Configfiles[i] = absf
			base := filepath.Base(absf)
			before := len(confs)
			loaded, err := readConfigFileWithErr(absf)
			if err != nil {
				if cli.WebUI == "" {
					log.Fatal().Err(err).Str("file", absf).Msg("Cannot read configuration")
				}
				if !errors.Is(err, os.ErrNotExist) {
					log.Error().Err(err).Str("file", absf).Msg("Repair configuration in the web interface")
				}
			} else {
				confs = append(confs, loaded...)
			}
			added := len(confs) - before
			for j := range added {
				if added > 1 {
					confNames = append(confNames, fmt.Sprintf("%s #%d", base, j+1))
				} else {
					confNames = append(confNames, base)
				}
			}
		}

		if len(confs) == 0 {
			if cli.WebUI == "" {
				log.Fatal().
					Str("stage", "readconfig").
					Msg("no valid configuration found; use --webui :8080 to create one in the browser")
			}
			webui.Global.SetConfigFiles(cli.Configfiles)
			webui.Global.SetConfigs(nil)
			webui.Global.SetRunFunc(nil)
			webuiOnce.Do(func() { go webui.Serve(webuiAddr) })
			time.Sleep(5 * time.Second)
			continue
		}

		inheritConfigValues(confs)

		logConf := confs[0].Log

		if logConf.Timeformat == "" {
			logConf.Timeformat = timeformat
		}

		if !loggerConfigured || !cmp.Equal(lastLogConf, logConf) {
			log.Logger = logger.CreateLoggerWithOptions(logConf, stderrLevel, cli.Silent)
			lastLogConf = logConf
			loggerConfigured = true
		}

		// Determine webUI address from config file.
		if webuiAddr == "" && confs[0].WebUI.Addr != "" {
			webuiAddr = confs[0].WebUI.Addr
		}

		validcron := confs[0].HasValidCronSpec()

		// Register config summaries and run callback; start server once.
		if webuiAddr != "" {
			webui.Global.SetConfigFiles(cli.Configfiles)
			webui.Global.SetConfigs(buildWebUIConfigInfos(confs, confNames, validcron))
			currentConfs := confs
			webui.Global.SetRunFunc(func(idx int) {
				if idx < 0 {
					for i, c := range currentConfs {
						runBackup(c, i)
					}
				} else if idx < len(currentConfs) {
					runBackup(currentConfs[idx], idx)
				}
			})
			webuiOnce.Do(func() {
				go webui.Serve(webuiAddr)
			})
		}

		var c *cron.Cron

		if validcron {
			c = cron.New()
			c.Start()
		}

		sourcecount := 0
		destinationcount := 0
		// one pair per source-destination
		for num, conf := range confs {
			pairs := conf.Source.Count() * conf.Destination.Count()
			sourcecount += conf.Source.Count()
			destinationcount += conf.Destination.Count()
			log.Info().
				Int("sources", conf.Source.Count()).
				Int("destinations", conf.Destination.Count()).
				Int("pairs", pairs).
				Msg("Configuration loaded")

			if conf.HasValidCronSpec() && validcron {
				conf := conf // https://stackoverflow.com/questions/57095167/how-do-i-create-multiple-cron-function-by-looping-through-a-list
				num := num

				logNextRun(conf)

				_, err := c.AddFunc(conf.Cron, func() {
					runBackup(conf, num)
				})
				if err != nil {
					log.Fatal().
						Int("sources", conf.Source.Count()).
						Int("destinations", conf.Destination.Count()).
						Int("pairs", pairs).
						Msg(err.Error())
				}
			} else {
				runBackup(conf, num)
			}
		}

		if validcron {
			if confs[0].HasAllPrometheusConf() {
				prometheus.CountSourcesConfigured.Set(float64(sourcecount))
				prometheus.CountDestinationsConfigured.Set(float64(destinationcount))
				if init {
					go prometheus.Serve(confs[0].Metrics.Prometheus)
					init = false
				}
			}
			reload = playsForever(c, cli.Configfiles, confs)
			log.Info().Msg("reloading config...")
		} else if webuiAddr != "" {
			// No cron but web UI is active: stay alive and watch for config changes.
			reload = playsForever(nil, cli.Configfiles, confs)
			if reload {
				log.Info().Msg("reloading config...")
			}
		}
		if !reload {
			break
		}
	}
	os.Exit(int(logger.GetExitCode()))
}

func buildWebUIConfigInfos(confs []*types.Conf, confNames []string, validcron bool) []webui.ConfigInfo {
	infos := make([]webui.ConfigInfo, len(confs))
	for i, c := range confs {
		info := webui.ConfigInfo{
			Index:   i,
			Name:    confNames[i],
			Sources: c.Source.Count(),
			Dests:   c.Destination.Count(),
		}
		if validcron && c.HasValidCronSpec() {
			info.CronSpec = c.Cron
			if next, err := c.GetNextRun(); err == nil {
				info.NextRun = next.Format(time.RFC3339)
			}
		}
		infos[i] = info
	}
	return infos
}

func logNextRun(conf *types.Conf) {
	nextRun, err := conf.GetNextRun()
	if err == nil {
		log.Info().
			Str("next", nextRun.String()).
			Str("cron", conf.Cron).
			Msg("Next cron run")
	}
}
