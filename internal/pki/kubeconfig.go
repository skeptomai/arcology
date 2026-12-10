/*
Copyright 2026 The Arcology Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package pki

import (
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// BuildKubeconfig writes a kubeconfig with the CA and client certificate embedded, one cluster,
// one user and one context named after the cluster.
func BuildKubeconfig(clusterName, server, user string, caPEM, certPEM, keyPEM []byte) ([]byte, error) {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters[clusterName] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: caPEM}
	cfg.AuthInfos[user] = &clientcmdapi.AuthInfo{ClientCertificateData: certPEM, ClientKeyData: keyPEM}
	ctxName := user + "@" + clusterName
	cfg.Contexts[ctxName] = &clientcmdapi.Context{Cluster: clusterName, AuthInfo: user}
	cfg.CurrentContext = ctxName
	return clientcmd.Write(*cfg)
}

// KubeconfigServer returns the server URL of the first cluster in a kubeconfig, or "".
func KubeconfigServer(data []byte) string {
	cfg, err := clientcmd.Load(data)
	if err != nil {
		return ""
	}
	for _, c := range cfg.Clusters {
		return c.Server
	}
	return ""
}

// KubeconfigClientCert returns the embedded client certificate PEM, or nil.
func KubeconfigClientCert(data []byte) []byte {
	cfg, err := clientcmd.Load(data)
	if err != nil {
		return nil
	}
	for _, a := range cfg.AuthInfos {
		return a.ClientCertificateData
	}
	return nil
}

// KubeconfigCA returns the embedded CA PEM, or nil.
func KubeconfigCA(data []byte) []byte {
	cfg, err := clientcmd.Load(data)
	if err != nil {
		return nil
	}
	for _, c := range cfg.Clusters {
		return c.CertificateAuthorityData
	}
	return nil
}
