*** Settings ***
Documentation       Two labs share a host bridge that containerlab creates: neither lab changes
...                 the ports of the other one, and the bridge stays until both are destroyed.
...                 https://github.com/srl-labs/containerlab/issues/3613

Library             OperatingSystem
Library             Process
Resource            ../common.robot
Resource            ../bridges.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-a}                bridge-shared-a
${lab-b}                bridge-shared-b
${topo-a}               36-bridge-shared-a.clab.yml
${topo-b}               36-bridge-shared-b.clab.yml
${initial-vars}         36-bridge-shared-b.vars.initial.yml
${extra-port-vars}      36-bridge-shared-b.vars.extra-port.yml
${take-over-vars}       36-bridge-shared-b.vars.take-over.yml
${runtime}              docker
${bridge-name}          br-36-shared
${a1-ip}                192.168.36.1
${b1-ip}                192.168.36.2


*** Test Cases ***
Deploy lab A creates the shared bridge
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo-a}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Created bridge
    Bridge Should Be Created By Containerlab    ${bridge-name}
    Host Interface Should Be Attached To Bridge    a1-eth1    ${bridge-name}

Deploy lab B joins the shared bridge
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    Created bridge
    Host Interface Should Be Attached To Bridge    b1-eth1    ${bridge-name}
    Bridge Lab Users Should Be    ${bridge-name}    2

The labs reach each other over the shared bridge
    Ping From Node    a1    ${b1-ip}    lab=${lab-a}

Dry run of lab B plans no changes to the ports of lab A
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${initial-vars} --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes
    Should Not Contain    ${output}    a1-eth1

Lab B adds a port without touching lab A
    ${a1_before} =    Node Runtime Identity    a1    lab=${lab-a}
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${extra-port-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    added links
    Should Not Contain    ${output}    a1-eth1
    Host Interface Should Be Attached To Bridge    b1-eth2    ${bridge-name}
    Host Interface Should Be Attached To Bridge    a1-eth1    ${bridge-name}
    ${a1_after} =    Node Runtime Identity    a1    lab=${lab-a}
    Should Be Equal As Strings    ${a1_after}    ${a1_before}

Lab B deletes only its own port
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    deleted endpoints
    Should Not Contain    ${output}    a1-eth1
    Host Interface Should Not Exist    b1-eth2
    Host Interface Should Be Attached To Bridge    a1-eth1    ${bridge-name}
    Ping From Node    a1    ${b1-ip}    lab=${lab-a}

Lab B cannot take over the port of lab A
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${take-over-vars}
    Should Not Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    owned by another lab    collapse_spaces=True
    Host Interface Should Be Attached To Bridge    a1-eth1    ${bridge-name}
    Ping From Node    a1    ${b1-ip}    lab=${lab-a}

Redeploy of lab A keeps lab B connected
    ${rc}    ${output} =    Run Clab Command    redeploy -t ${CURDIR}/${topo-a}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    Deleted bridge
    Host Interface Should Be Attached To Bridge    b1-eth1    ${bridge-name}
    Host Interface Should Be Attached To Bridge    a1-eth1    ${bridge-name}
    Ping From Node    a1    ${b1-ip}    lab=${lab-a}

Destroy of lab A keeps the bridge for lab B
    ${rc}    ${output} =    Run Clab Command    destroy -t ${CURDIR}/${topo-a}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Keeping bridge
    Host Interface Should Not Exist    a1-eth1
    Host Interface Should Be Attached To Bridge    b1-eth1    ${bridge-name}
    Bridge Lab Users Should Be    ${bridge-name}    1

Deploy of lab A after a destroy without cleanup joins the bridge again
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo-a}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    Created bridge
    Host Interface Should Be Attached To Bridge    a1-eth1    ${bridge-name}
    Bridge Lab Users Should Be    ${bridge-name}    2
    Ping From Node    a1    ${b1-ip}    lab=${lab-a}

Lab A reconciles a port it deployed with an earlier release
    [Documentation]    The port of lab A gets the marker of earlier releases, which has no lab
    ...    name. Lab A records the port in its state and still takes it for its own.
    Mark Host Interface As Deployed By An Earlier Release    a1-eth1    ${lab-a}    ${bridge-name}
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo-a} --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes

Dry run of lab B leaves a port of an earlier release of lab A alone
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${initial-vars} --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes
    Should Not Contain    ${output}    a1-eth1

Destroy of lab B with cleanup keeps the bridge for lab A
    [Documentation]    The port of lab A carries the marker of earlier releases since the tests
    ...    above, and lab B has a bridge node of the same name: its destroy must not take the
    ...    port for its own.
    ${rc}    ${output} =    Run Clab Command
    ...    destroy -t ${CURDIR}/${topo-b} --vars ${CURDIR}/${initial-vars} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Keeping bridge
    Should Not Contain    ${output}    Deleted port
    Host Interface Should Not Exist    b1-eth1
    Host Interface Should Be Attached To Bridge    a1-eth1    ${bridge-name}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${runtime-cli-exec} clab-${lab-a}-a1 ip link show eth1
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Destroy of the last lab deletes the bridge
    ${rc}    ${output} =    Run Clab Command    destroy -t ${CURDIR}/${topo-a} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Deleted bridge
    Bridge Should Not Exist    ${bridge-name}


*** Keywords ***
Setup
    Set Runtime Exec Command
    Teardown

Teardown
    Run Clab Command    destroy --name ${lab-a} --cleanup
    Run Clab Command    destroy --name ${lab-b} --cleanup
    Run    sudo ip link del ${bridge-name}
