// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type manifestEnv struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
}

type manifestDoc struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Data map[string]string `yaml:"data"`
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Env          []manifestEnv `yaml:"env"`
					VolumeMounts []struct {
						Name      string `yaml:"name"`
						MountPath string `yaml:"mountPath"`
						SubPath   string `yaml:"subPath"`
					} `yaml:"volumeMounts"`
				} `yaml:"containers"`
				Volumes []struct {
					Name      string `yaml:"name"`
					ConfigMap *struct {
						Name  string `yaml:"name"`
						Items []struct {
							Key  string `yaml:"key"`
							Path string `yaml:"path"`
						} `yaml:"items"`
					} `yaml:"configMap"`
				} `yaml:"volumes"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

// TestDeployManifestApps: deploy/surveyor.yaml would start serve. The
// file SURVEYOR_APPS names is a key of a ConfigMap in the manifest,
// mounted at that path; it parses as serve reads it; and the Deployment
// sets none of the single-App variables serve refuses alongside --apps.
// A manifest that can't start fails here rather than in a rollout.
func TestDeployManifestApps(t *testing.T) {
	data, err := os.ReadFile("../../deploy/surveyor.yaml")
	if err != nil {
		t.Fatal(err)
	}
	configMaps := map[string]map[string]string{}
	var deployments []manifestDoc
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc manifestDoc
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		switch doc.Kind {
		case "ConfigMap":
			configMaps[doc.Metadata.Name] = doc.Data
		case "Deployment":
			deployments = append(deployments, doc)
		}
	}
	if len(deployments) != 1 || len(deployments[0].Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("want one Deployment with one container; got %d Deployments", len(deployments))
	}
	pod := deployments[0].Spec.Template.Spec
	c := pod.Containers[0]

	stray := map[string]bool{"SURVEYOR_APP_ID": true, "SURVEYOR_APP_KEY_SECRET": true, "SURVEYOR_WEBHOOK_SECRET": true,
		"SURVEYOR_APP_SLUG": true, "SURVEYOR_MODE": true, "SURVEYOR_APPROVE_REPOS": true, "SURVEYOR_AUTHORS": true}
	appsPath := ""
	for _, e := range c.Env {
		if stray[e.Name] {
			t.Errorf("the Deployment sets %s, which serve refuses with --apps", e.Name)
		}
		if e.Name == "SURVEYOR_APPS" {
			appsPath = e.Value
		}
	}
	if appsPath == "" {
		t.Fatal("the Deployment does not set SURVEYOR_APPS")
	}

	// The ConfigMap key mounted at appsPath.
	var appsFile string
	found := false
	for _, m := range c.VolumeMounts {
		if m.SubPath != "" || path.Dir(appsPath) != strings.TrimSuffix(m.MountPath, "/") {
			continue
		}
		file := path.Base(appsPath)
		for _, v := range pod.Volumes {
			if v.Name != m.Name || v.ConfigMap == nil {
				continue
			}
			key := file
			if len(v.ConfigMap.Items) > 0 {
				key = ""
				for _, it := range v.ConfigMap.Items {
					if it.Path == file {
						key = it.Key
					}
				}
			}
			cm, ok := configMaps[v.ConfigMap.Name]
			if !ok {
				t.Fatalf("volume %s mounts ConfigMap %q, which the manifest doesn't define", v.Name, v.ConfigMap.Name)
			}
			if appsFile, found = cm[key]; !found {
				t.Fatalf("ConfigMap %s has no key %q for %s", v.ConfigMap.Name, key, appsPath)
			}
		}
	}
	if !found {
		t.Fatalf("SURVEYOR_APPS is %s, but no ConfigMap volume is mounted there", appsPath)
	}

	apps, err := parseApps([]byte(appsFile))
	if err != nil {
		t.Fatalf("the manifest's Apps file: %v", err)
	}
	legacy := 0
	for _, a := range apps {
		if a.LegacyPath {
			legacy++
		}
	}
	if legacy != 1 {
		t.Errorf("%d Apps serve /webhook, want 1 (the go-steer App's URL)", legacy)
	}
}
