*** Settings ***
Documentation       Lifecycle of Open vSwitch bridges: containerlab creates a missing bridge and
...                 deletes it once no lab uses it, and leaves a bridge created outside of
...                 containerlab as it is. The suite is skipped on a host without Open vSwitch.

Library             OperatingSystem
Library             Process
Resource            ../common.robot
Resource            ../bridges.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-name}             ovs-lifecycle
${lab-b}                ovs-lifecycle-b
${topo}                 38-ovs-bridge-lifecycle.clab.yml
${topo-b}               38-ovs-bridge-lifecycle-b.clab.yml
${initial-vars}         38-ovs-bridge-lifecycle.vars.initial.yml
${no-bridge-vars}       38-ovs-bridge-lifecycle.vars.no-bridge.yml
${user-bridges-vars}    38-ovs-bridge-lifecycle.vars.user-bridges.yml
${runtime}              docker
${ovs-vsctl}            sudo ovs-vsctl
${bridge-name}          ovs-38-life
${user-bridge-name}     ovs-38-user
${l2-bridge-name}       ovs-38-l2
${probe-bridge-name}    ovs-38-probe


*** Test Cases ***
Deploy creates the missing bridge
    OVS Bridge Should Not Exist    ${bridge-name}
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Created OVS bridge
    OVS Bridge Should Be Created By Containerlab    ${bridge-name}
    OVS Bridge Lab Users Should Be    ${bridge-name}    1
    OVS Port Should Be Attached To Bridge    n1-e1    ${bridge-name}

Deploy makes the bridge it created forward layer 2 control frames
    ${config} =    OVS Bridge Column    ${bridge-name}    other_config
    Should Contain    ${config}    forward-bpdu="true"

Repeated deploy changes nothing
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes

Second lab joins the bridge
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo-b}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    Created OVS bridge
    OVS Bridge Lab Users Should Be    ${bridge-name}    2
    OVS Port Should Be Attached To Bridge    b1-e1    ${bridge-name}

Dry run of the second lab plans no changes to the port of the first one
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo-b} --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes
    Should Not Contain    ${output}    n1-e1

Destroy of the second lab keeps the bridge for the first one
    ${rc}    ${output} =    Run Clab Command    destroy -t ${CURDIR}/${topo-b} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Keeping OVS bridge
    OVS Bridge Lab Users Should Be    ${bridge-name}    1
    OVS Port Should Be Attached To Bridge    n1-e1    ${bridge-name}

Apply deletes the bridge removed from the topology
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${no-bridge-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    deleted nodes
    Should Contain    ${output}    Deleted OVS bridge
    OVS Bridge Should Not Exist    ${bridge-name}
    Host Interface Should Not Exist    n1-e1

Dry run plans to create the bridge added to the topology
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars} --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    added nodes
    Should Contain    ${output}    ${bridge-name}
    OVS Bridge Should Not Exist    ${bridge-name}

Apply creates the bridge added to the topology
    ${n1_before} =    Node Runtime Identity    n1
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    added nodes
    OVS Bridge Should Be Created By Containerlab    ${bridge-name}
    OVS Port Should Be Attached To Bridge    n1-e1    ${bridge-name}
    ${n1_after} =    Node Runtime Identity    n1
    Should Be Equal As Strings    ${n1_after}    ${n1_before}

Apply creates a bridge deleted outside containerlab
    ${rc}    ${output} =    Run And Return Rc And Output    ${ovs-vsctl} del-br ${bridge-name}
    Should Be Equal As Integers    ${rc}    0
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Created OVS bridge
    OVS Bridge Should Be Created By Containerlab    ${bridge-name}
    OVS Port Should Be Attached To Bridge    n1-e1    ${bridge-name}

Apply attaches to bridges created outside containerlab
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${user-bridges-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    Created OVS bridge
    OVS Port Should Be Attached To Bridge    n1-e2    ${user-bridge-name}
    OVS Port Should Be Attached To Bridge    n1-e3    ${l2-bridge-name}

A bridge created outside containerlab is left as it is
    OVS Bridge Should Be Left Untouched    ${user-bridge-name}
    ${config} =    OVS Bridge Column    ${user-bridge-name}    other_config
    Should Not Contain    ${config}    forward-bpdu

A bridge created outside containerlab forwards layer 2 control frames when asked to
    ${ids} =    OVS Bridge Column    ${l2-bridge-name}    external_ids
    Should Be Equal As Strings    ${ids}    {}
    ${config} =    OVS Bridge Column    ${l2-bridge-name}    other_config
    Should Contain    ${config}    forward-bpdu="true"

Destroy deletes only the bridge containerlab created
    ${rc}    ${output} =    Run Clab Command
    ...    destroy -t ${CURDIR}/${topo} --vars ${CURDIR}/${user-bridges-vars} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Deleted OVS bridge
    OVS Bridge Should Not Exist    ${bridge-name}
    OVS Bridge Should Be Left Untouched    ${user-bridge-name}
    ${ports} =    Run    ${ovs-vsctl} list-ports ${user-bridge-name}; ${ovs-vsctl} list-ports ${l2-bridge-name}
    Should Be Empty    ${ports}
    Host Interface Should Not Exist    n1-e2


*** Keywords ***
Setup
    Set Runtime Exec Command
    ${available} =    Open vSwitch Is Available
    Skip If    not ${available}    Open vSwitch is not available on this host.
    Cleanup
    FOR    ${bridge}    IN    ${user-bridge-name}    ${l2-bridge-name}
        ${rc}    ${output} =    Run And Return Rc And Output    ${ovs-vsctl} add-br ${bridge}
        Log    ${output}
        Should Be Equal As Integers    ${rc}    0
    END

Teardown
    ${available} =    Open vSwitch Is Available
    IF    ${available}    Cleanup

Open vSwitch Is Available
    [Documentation]    Open vSwitch answers and its kernel datapath works: the bridge it creates
    ...    for the probe has a network device.
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${ovs-vsctl} --may-exist add-br ${probe-bridge-name} && sudo ip link show ${probe-bridge-name}
    Log    ${output}
    Run    ${ovs-vsctl} --if-exists del-br ${probe-bridge-name}
    RETURN    ${{ ${rc} == 0 }}

Cleanup
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Run Clab Command    destroy --name ${lab-b} --cleanup
    FOR    ${bridge}    IN    ${bridge-name}    ${user-bridge-name}    ${l2-bridge-name}
        Run    ${ovs-vsctl} --if-exists del-br ${bridge}
    END

OVS Bridge Should Not Exist
    [Arguments]    ${bridge}
    ${rc} =    Run And Return Rc    ${ovs-vsctl} br-exists ${bridge}
    Should Be Equal As Integers    ${rc}    2

OVS Bridge Column
    [Documentation]    A column of the Bridge record, such as external_ids or other_config.
    [Arguments]    ${bridge}    ${column}
    ${rc}    ${output} =    Run And Return Rc And Output    ${ovs-vsctl} get Bridge ${bridge} ${column}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    RETURN    ${output}

OVS Bridge Should Be Created By Containerlab
    [Documentation]    The bridge exists and carries the marks of a bridge containerlab created
    ...    and a lab uses.
    [Arguments]    ${bridge}
    ${ids} =    OVS Bridge Column    ${bridge}    external_ids
    Should Contain    ${ids}    containerlab-bridge="true"
    Should Contain    ${ids}    clab-u-

OVS Bridge Should Be Left Untouched
    [Documentation]    The bridge created outside containerlab exists and has no containerlab marks.
    [Arguments]    ${bridge}
    ${ids} =    OVS Bridge Column    ${bridge}    external_ids
    Should Be Equal As Strings    ${ids}    {}

OVS Bridge Lab Users Should Be
    [Documentation]    The number of labs recorded as users of a bridge containerlab created.
    [Arguments]    ${bridge}    ${users}
    ${ids} =    OVS Bridge Column    ${bridge}    external_ids
    ${count} =    Get Count    ${ids}    clab-u-
    Should Be Equal As Integers    ${count}    ${users}

OVS Port Should Be Attached To Bridge
    [Arguments]    ${port}    ${bridge}
    ${rc}    ${output} =    Run And Return Rc And Output    ${ovs-vsctl} port-to-br ${port}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Be Equal As Strings    ${output}    ${bridge}
