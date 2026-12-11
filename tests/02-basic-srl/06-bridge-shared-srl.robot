*** Settings ***
Documentation       SR Linux and linux nodes of two labs share a host bridge that containerlab
...                 creates. Lab B also attaches SR Linux to a bridge in the namespace of a
...                 container. Changing and destroying one lab keeps the other one connected.

Library             OperatingSystem
Library             Process
Resource            ../common.robot
Resource            ../bridges.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-a}                bridge-srl-a
${lab-b}                bridge-srl-b
${topo-a}               06-bridge-shared-srl-a.clab.yml
${topo-b}               06-bridge-shared-srl-b.clab.yml
${initial-vars}         06-bridge-shared-srl-b.vars.initial.yml
${add-client-vars}      06-bridge-shared-srl-b.vars.add-client.yml
${runtime}              docker
${bridge-name}          br-06-srl
${srla-ip}              192.168.6.1
${srlb-ip}              192.168.6.2
${srlb-ns-ip}           192.168.16.2


*** Test Cases ***
Deploy lab A creates the shared bridge
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo-a}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Created bridge
    Bridge Should Be Created By Containerlab    ${bridge-name}
    Host Interface Should Be Attached To Bridge    srla-e1-1    ${bridge-name}
    Host Interface Should Be Attached To Bridge    la-eth1    ${bridge-name}

Deploy lab B joins the shared bridge
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Host Interface Should Be Attached To Bridge    srlb-e1-1    ${bridge-name}
    Host Interface Should Be Attached To Bridge    lb-eth1    ${bridge-name}
    Bridge Lab Users Should Be    ${bridge-name}    2

SR Linux nodes of both labs reach each other over the shared bridge
    Wait Until Keyword Succeeds    90s    5s
    ...    Ping From SR Linux    srla    ${srlb-ip}    ${lab-a}

Linux client reaches SR Linux over the bridge in the namespace of lb
    Wait Until Keyword Succeeds    60s    5s
    ...    Ping From Node    lc    ${srlb-ns-ip}    lab=${lab-b}

Apply of lab B adds a client and leaves lab A alone
    ${srla_before} =    Node Runtime Identity    srla    lab=${lab-a}
    ${srlb_before} =    Node Runtime Identity    srlb    lab=${lab-b}
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${add-client-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    added nodes
    Should Not Contain    ${output}    deleted endpoints
    Should Not Contain    ${output}    srla-e1-1
    Host Interface Should Be Attached To Bridge    lb2-eth1    ${bridge-name}
    Host Interface Should Be Attached To Bridge    srla-e1-1    ${bridge-name}
    ${srla_after} =    Node Runtime Identity    srla    lab=${lab-a}
    Should Be Equal As Strings    ${srla_after}    ${srla_before}
    ${srlb_after} =    Node Runtime Identity    srlb    lab=${lab-b}
    Should Be Equal As Strings    ${srlb_after}    ${srlb_before}
    Wait Until Keyword Succeeds    30s    5s
    ...    Ping From Node    lb2    ${srla-ip}    lab=${lab-b}
    Ping From Node    lc    ${srlb-ns-ip}    lab=${lab-b}

Dry run of lab A plans no changes to the ports of lab B
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo-a} --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes

Destroy of lab A keeps the bridge for lab B
    ${rc}    ${output} =    Run Clab Command    destroy -t ${CURDIR}/${topo-a} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Keeping bridge
    Host Interface Should Not Exist    srla-e1-1
    Host Interface Should Be Attached To Bridge    srlb-e1-1    ${bridge-name}
    Wait Until Keyword Succeeds    30s    5s
    ...    Ping From Node    lb2    ${srlb-ip}    lab=${lab-b}

Destroy of lab B deletes the bridge
    ${rc}    ${output} =    Run Clab Command
    ...    destroy -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${add-client-vars} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Deleted bridge
    Bridge Should Not Exist    ${bridge-name}


*** Keywords ***
Setup
    # the bridge in a container namespace is not tested with podman, see 24-bridge-in-ns
    Skip If    '${runtime}' == 'podman'
    Set Runtime Exec Command
    Teardown

Teardown
    Run Clab Command    destroy --name ${lab-a} --cleanup
    Run Clab Command    destroy --name ${lab-b} --cleanup
    Run    sudo ip link del ${bridge-name}

Ping From SR Linux
    [Arguments]    ${node}    ${address}    ${lab}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${runtime-cli-exec} clab-${lab}-${node} ip netns exec srbase-default ping -c 2 -w 3 ${address}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    0% packet loss
