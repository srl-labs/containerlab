*** Settings ***
Documentation       Apply reconciles a bridge in the namespace of a container: clients join and
...                 leave, the container is recreated, the bridge moves to another container and
...                 is removed. The containers are attached to a host bridge containerlab creates.

Library             OperatingSystem
Library             Process
Resource            ../common.robot
Resource            ../bridges.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-name}             bridge-ns-reconcile
${topo}                 37-bridge-ns-reconcile.clab.yml
${initial-vars}         37-bridge-ns-reconcile.vars.initial.yml
${add-c3-vars}          37-bridge-ns-reconcile.vars.add-c3.yml
${remove-c2-vars}       37-bridge-ns-reconcile.vars.remove-c2.yml
${holder-drift-vars}    37-bridge-ns-reconcile.vars.holder-drift.yml
${move-bridge-vars}     37-bridge-ns-reconcile.vars.move-bridge.yml
${no-bridge-vars}       37-bridge-ns-reconcile.vars.no-bridge.yml
${runtime}              docker
${uplink-bridge}        br-37-up
${c2-ip}                192.168.37.2
${c3-ip}                192.168.37.3


*** Test Cases ***
Deploy creates the bridge in the container and the host bridge
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Bridge In Container Should Be Created By Containerlab    bp1
    Port In Container Should Be Attached    bp1    c1eth1
    Port In Container Should Be Attached    bp1    c2eth1
    Ping From Node    c1    ${c2-ip}
    Bridge Should Be Created By Containerlab    ${uplink-bridge}
    Host Interface Should Be Attached To Bridge    bp1-eth1    ${uplink-bridge}
    Host Interface Should Be Attached To Bridge    bp2-eth1    ${uplink-bridge}

Repeated deploy changes nothing
    Deploy Should Change Nothing    ${initial-vars}

Apply adds a client to the bridge
    ${c1_before} =    Node Runtime Identity    c1
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${add-c3-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    added nodes
    Should Contain    ${output}    added links
    Should Not Contain    ${output}    c1:eth1
    Port In Container Should Be Attached    bp1    c3eth1
    Ping From Node    c1    ${c3-ip}
    ${c1_after} =    Node Runtime Identity    c1
    Should Be Equal As Strings    ${c1_after}    ${c1_before}

Added client is idempotent
    Deploy Should Change Nothing    ${add-c3-vars}

Apply removes a client from the bridge
    ${c1_before} =    Node Runtime Identity    c1
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${remove-c2-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    deleted nodes
    Should Contain    ${output}    br01|bp1:c2eth1
    Should Not Contain    ${output}    recreated
    Port In Container Should Not Exist    bp1    c2eth1
    Ping From Node    c1    ${c3-ip}
    ${c1_after} =    Node Runtime Identity    c1
    Should Be Equal As Strings    ${c1_after}    ${c1_before}

Removed client is idempotent
    Deploy Should Change Nothing    ${remove-c2-vars}

Apply recreates the container of the bridge and keeps the clients connected
    ${bp1_before} =    Node Runtime Identity    bp1
    ${c1_before} =    Node Runtime Identity    c1
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${holder-drift-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    bp1 (config drift: Env)
    Should Contain    ${output}    br01|bp1
    ${bp1_after} =    Node Runtime Identity    bp1
    Should Not Be Equal As Strings    ${bp1_after}    ${bp1_before}
    ${c1_after} =    Node Runtime Identity    c1
    Should Be Equal As Strings    ${c1_after}    ${c1_before}
    Bridge In Container Should Be Created By Containerlab    bp1
    Port In Container Should Be Attached    bp1    c1eth1
    Port In Container Should Be Attached    bp1    c3eth1
    # the client interfaces survive with the addresses exec gave them
    Ping From Node    c1    ${c3-ip}
    Host Interface Should Be Attached To Bridge    bp1-eth1    ${uplink-bridge}

Recreated container is idempotent
    Deploy Should Change Nothing    ${holder-drift-vars}

Apply moves the bridge to another container
    ${c1_before} =    Node Runtime Identity    c1
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${move-bridge-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    br01|bp2
    Should Not Contain    ${output}    recreated
    Bridge In Container Should Not Exist    bp1
    Bridge In Container Should Be Created By Containerlab    bp2
    Port In Container Should Be Attached    bp2    c1eth1
    Port In Container Should Be Attached    bp2    c3eth1
    ${c1_after} =    Node Runtime Identity    c1
    Should Be Equal As Strings    ${c1_after}    ${c1_before}

Moved bridge is idempotent
    Deploy Should Change Nothing    ${move-bridge-vars}

Apply deletes the bridge removed from the topology
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${no-bridge-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    deleted nodes
    Should Contain    ${output}    br01|bp2
    Bridge In Container Should Not Exist    bp2
    Port In Container Should Not Exist    bp2    c1eth1

Removed bridge is idempotent
    Deploy Should Change Nothing    ${no-bridge-vars}

Destroy deletes the host bridge
    ${rc}    ${output} =    Run Clab Command
    ...    destroy -t ${CURDIR}/${topo} --vars ${CURDIR}/${no-bridge-vars} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Deleted bridge
    Bridge Should Not Exist    ${uplink-bridge}


*** Keywords ***
Setup
    # the bridge in a container namespace is not tested with podman, see 24-bridge-in-ns
    Skip If    '${runtime}' == 'podman'
    Set Runtime Exec Command
    Teardown

Teardown
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Run    sudo ip link del ${uplink-bridge}

Deploy Should Change Nothing
    [Arguments]    ${vars}
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes

Run In Container Namespace
    [Documentation]    Runs a command of the host in the network namespace of a container.
    [Arguments]    ${node}    ${command}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo nsenter -t $(sudo ${runtime} inspect -f '{{.State.Pid}}' clab-${lab-name}-${node}) -n ${command}
    Log    ${output}
    RETURN    ${rc}    ${output}

Bridge In Container Should Be Created By Containerlab
    [Arguments]    ${node}
    ${rc}    ${output} =    Run In Container Namespace    ${node}    ip -d link show dev br01
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    ,UP
    Should Contain    ${output}    alias containerlab:bridge

Bridge In Container Should Not Exist
    [Arguments]    ${node}
    ${rc}    ${output} =    Run In Container Namespace    ${node}    ip link show dev br01
    Should Not Be Equal As Integers    ${rc}    0

Port In Container Should Be Attached
    [Arguments]    ${node}    ${port}
    ${rc}    ${output} =    Run In Container Namespace    ${node}    ip link show dev ${port}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    master br01
    Should Contain    ${output}    state UP

Port In Container Should Not Exist
    [Arguments]    ${node}    ${port}
    ${rc}    ${output} =    Run In Container Namespace    ${node}    ip link show dev ${port}
    Should Not Be Equal As Integers    ${rc}    0
