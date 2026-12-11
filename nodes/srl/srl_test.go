package srl

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	clablinks "github.com/srl-labs/containerlab/links"
	clabnodes "github.com/srl-labs/containerlab/nodes"
	clabtypes "github.com/srl-labs/containerlab/types"
)

func TestSRLLinkApplyMode(t *testing.T) {
	if got := (&srl{}).LinkApplyMode(context.Background()); got != clabnodes.LinkApplyModeLive {
		t.Fatalf("LinkApplyMode() = %q, want %q", got, clabnodes.LinkApplyModeLive)
	}
}

func TestSRLInterfaceParsing(t *testing.T) {
	tests := map[string]struct {
		endpoints        []*clablinks.EndpointVeth
		node             *srl
		checkErrContains string
		resultEps        []string
	}{
		"alias-parse": {
			endpoints: []*clablinks.EndpointVeth{
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "ethernet-1/1",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "ethernet-3/2",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "ethernet-2/3/4",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "ethernet-1/5",
					},
				},
			},
			node: &srl{
				DefaultNode: clabnodes.DefaultNode{
					Cfg: &clabtypes.NodeConfig{
						ShortName: "srl",
					},
					InterfaceRegexp: InterfaceRegexp,
				},
			},
			checkErrContains: "",
			resultEps: []string{
				"e1-1", "e3-2", "e2-3-4", "e1-5",
			},
		},
		"original-parse": {
			endpoints: []*clablinks.EndpointVeth{
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "e1-2",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "e1-2-4",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "e3-6",
					},
				},
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "mgmt0",
					},
				},
			},
			node: &srl{
				DefaultNode: clabnodes.DefaultNode{
					Cfg: &clabtypes.NodeConfig{
						ShortName:   "srl",
						NetworkMode: "none",
					},
					InterfaceRegexp: InterfaceRegexp,
				},
			},
			checkErrContains: "",
			resultEps: []string{
				"e1-2", "e1-2-4", "e3-6", "mgmt0",
			},
		},
		"parse-fail": {
			endpoints: []*clablinks.EndpointVeth{
				{
					EndpointGeneric: clablinks.EndpointGeneric{
						IfaceName: "eth0",
					},
				},
			},
			node: &srl{
				DefaultNode: clabnodes.DefaultNode{
					Cfg: &clabtypes.NodeConfig{
						ShortName: "srl",
					},
					InterfaceRegexp: InterfaceRegexp,
					InterfaceHelp:   InterfaceHelp,
				},
			},
			checkErrContains: InterfaceHelp,
			resultEps:        []string{},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(tt *testing.T) {
			foundError := false
			tc.node.OverwriteNode = tc.node

			for _, ep := range tc.endpoints {
				gotEndpointErr := tc.node.AddEndpoint(ep)
				if gotEndpointErr != nil {
					foundError = true

					t.Errorf("got error for endpoint %+v", gotEndpointErr)
				}
			}

			if !foundError {
				gotCheckErr := tc.node.CheckInterfaceName()
				if gotCheckErr != nil {
					foundError = true

					if tc.checkErrContains != "" && !(strings.Contains(
						fmt.Sprint(gotCheckErr), tc.checkErrContains)) {
						t.Errorf(
							"got error for check %+v, want %+v",
							gotCheckErr,
							tc.checkErrContains,
						)
					}
				}

				if tc.checkErrContains != "" && !foundError {
					t.Errorf("got no error for check interface, want %s", tc.checkErrContains)
				}

				if !foundError {
					for idx, ep := range tc.node.Endpoints {
						if ep.GetIfaceName() != tc.resultEps[idx] {
							t.Errorf("got wrong mapped endpoint %q (%q), want %q",
								ep.GetIfaceName(), ep.GetIfaceAlias(), tc.resultEps[idx])
						}
					}
				}
			}
		})
	}
}

func TestSRLAdminPasswordConfig(t *testing.T) {
	tests := map[string]struct {
		password string
		want     string // line expected in the rendered config, empty means no password line
	}{
		"kind-default-not-rendered": {password: "NokiaSrl1!"},
		"override": {
			password: "ThisIsASafePassword!",
			want:     `set / system aaa authentication admin-user password "ThisIsASafePassword!"`,
		},
		"quotes-and-backslash-escaped": {
			password: `p"a\ss!`,
			want:     `set / system aaa authentication admin-user password "p\"a\\ss!"`,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(tt *testing.T) {
			n := &srl{DefaultNode: clabnodes.DefaultNode{Cfg: &clabtypes.NodeConfig{
				ShortName:   "srl",
				Credentials: clabtypes.NodeCredentials{Username: "admin", Password: tc.password},
			}}}

			buf := new(bytes.Buffer)

			err := srlCfgTpl.Execute(buf, srlTemplateData{
				AdminPassword: n.adminPasswordOverride(context.Background()),
			})
			if err != nil {
				tt.Fatalf("template execute: %v", err)
			}

			hasLine := strings.Contains(buf.String(), "admin-user password")
			if tc.want == "" && hasLine {
				tt.Errorf("unexpected admin-user password line in config:\n%s", buf.String())
			}

			if tc.want != "" && !strings.Contains(buf.String(), tc.want+"\n") {
				tt.Errorf("config does not contain %q:\n%s", tc.want, buf.String())
			}
		})
	}
}
