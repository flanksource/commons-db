//go:build !wasm

package kubernetes

import (
	"context"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/flanksource/commons-db/cache"
	"github.com/flanksource/commons/console"
	"github.com/flanksource/commons/files"
	"github.com/flanksource/commons/logger"
	"github.com/henvic/httpretty"
	"github.com/samber/lo"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// ErrNoCluster is returned by AmbientConfig and NewClient when no kubeconfig or in-cluster configuration exists.
var ErrNoCluster = errors.New("no kubernetes cluster configured: name a connection, or set $KUBECONFIG / ~/.kube/config")

var sensitiveUrls = []*regexp.Regexp{
	regexp.MustCompile("/api/v1/namespaces/.*/secrets"),
	regexp.MustCompile("/api/v1/namespaces/.*/connections"),
	regexp.MustCompile("/api/v1/namespaces/.*/serviceaccounts/default/token"),
}

// AmbientConfig is how to reach the cluster this process uses when none is
// named: the first of kubeconfigPaths that exists, which default to $KUBECONFIG
// and ~/.kube/config, or else the service account of the pod it runs in.
func AmbientConfig(log logger.Logger, kubeconfigPaths ...string) (*rest.Config, error) {
	if len(kubeconfigPaths) == 0 {
		kubeconfigPaths = []string{os.Getenv("KUBECONFIG"), os.ExpandEnv("$HOME/.kube/config")}
	}

	for _, path := range kubeconfigPaths {
		if files.Exists(path) {
			if configBytes, err := os.ReadFile(path); err != nil {
				return nil, err
			} else {
				log.Infof("Using kubeconfig %s", path)
				return configFromKubeconfig(configBytes)
			}
		}
	}

	if config, err := rest.InClusterConfig(); err == nil {
		return trace(log, config), nil
	}
	return nil, ErrNoCluster
}

func configFromKubeconfig(kubeConfig []byte) (*rest.Config, error) {
	clientConfig, err := clientcmd.NewClientConfigFromBytes(kubeConfig)
	if err != nil {
		return nil, err
	}

	apiConfig, err := clientConfig.MergedRawConfig()
	if err != nil {
		return nil, err
	}
	name, server := GetClusterNameFromKubeconfig(&apiConfig)
	_ = clusterNames.Set(context.TODO(), server, name)

	config, err := clientConfig.ClientConfig()
	if err != nil {
		return nil, err
	}
	return trace(logger.GetLogger("k8s."+name), config), nil
}

var clusterNames = cache.NewCache[string]("clusterNames", time.Hour*24)

func trace(clogger logger.Logger, config *rest.Config) *rest.Config {
	clogger.Tracef("creating new client-go for %s ", GetClusterName(config))
	if clogger.IsLevelEnabled(7) {
		clogger.Infof("tracing kubernetes API calls")
		logger := &httpretty.Logger{
			Time:           true,
			TLS:            clogger.IsLevelEnabled(8),
			RequestHeader:  true,
			RequestBody:    clogger.IsLevelEnabled(9),
			ResponseHeader: true,
			ResponseBody:   clogger.IsLevelEnabled(8),
			Colors:         true, // erase line if you don't like colors
			Formatters:     []httpretty.Formatter{&httpretty.JSONFormatter{}},
		}

		config.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
			return logger.RoundTripper(rt)
		}
		logger.SetFilter(func(r *http.Request) (bool, error) {
			for _, url := range sensitiveUrls {
				if url.MatchString(r.URL.Path) {
					clogger.Tracef("%s %s (Skipping sensitive URL)", console.Greenf("%s", r.Method), r.URL.Path)
					return true, nil
				}
			}
			return false, nil
		})
	}
	return config
}

func argsToMap(args []string) map[string]string {
	m := make(map[string]string)
	k := ""
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			k = arg[2:]
		} else if strings.HasPrefix(arg, "-") {
			k = arg[1:]
		} else if k != "" {
			m[k] = arg
			k = ""
		}

	}
	return m
}

func GetClusterNameFromKubeconfig(config *clientcmdapi.Config) (clusterName string, server string) {
	auth := config.AuthInfos[config.CurrentContext]
	cluster := config.Clusters[config.CurrentContext]
	if cluster != nil {
		server = cluster.Server
	}

	if auth != nil && auth.Exec != nil {
		if strings.Contains(auth.Exec.Command, "gcloud") {
			clusterName = "gke:" + config.CurrentContext
			return
		}
		if auth.Exec.Command == "aws" {
			args := argsToMap(auth.Exec.Args)
			if name, ok := args["cluster-name"]; ok {
				clusterName = "eks:" + name
				return
			}
		}
	}

	if !lo.Contains([]string{"", "default", "gke_default", "kubernetes"}, config.CurrentContext) {
		// context name is usually more descriptive
		clusterName = "kubeconfig:" + config.CurrentContext
	}
	return clusterName, server
}

// GetClusterName returns the name of the cluster
func GetClusterName(config *rest.Config) string {
	if name, err := clusterNames.Get(context.TODO(), config.Host); err == nil && name != "" {
		return name
	}

	clusterName := ""
	if config.ExecProvider != nil {
		switch config.ExecProvider.Command {
		case "aws":
			args := argsToMap(config.ExecProvider.Args)
			if name, ok := args["cluster-name"]; ok {
				clusterName = "eks:" + name
			}
		case "gke-gcloud-auth-plugin":
			args := argsToMap(config.ExecProvider.Args)
			if name, ok := args["cluster"]; ok {
				clusterName = "gke:" + name
			}
		}
	}

	if clusterName != "" {
		_ = clusterNames.Set(context.TODO(), config.Host, clusterName)
		return clusterName
	}

	return config.Host
}
