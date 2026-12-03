*** Settings ***
Library             OperatingSystem
Library             Process
Resource            ../common.robot
Resource            ../bridges.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-name}             bridge-lifecycle
${topo}                 35-bridge-lifecycle.clab.yml
${initial-vars}         35-bridge-lifecycle.vars.initial.yml
${no-bridge-vars}       35-bridge-lifecycle.vars.no-bridge.yml
${user-bridge-vars}     35-bridge-lifecycle.vars.user-bridge.yml
${runtime}              docker
${bridge-name}          br-35-life
${user-bridge-name}     br-35-user


*** Test Cases ***
Deploy creates the missing bridge
    Bridge Should Not Exist    ${bridge-name}
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Created bridge
    Bridge Should Be Created By Containerlab    ${bridge-name}
    Host Interface Should Be Attached To Bridge    n1-e1    ${bridge-name}

Deploy installs the forwarding rules of the bridge
    Skip If    '${runtime}' != 'docker'
    ${count} =    Forwarding Rule Count    ${bridge-name}
    Should Be True    ${count} > 0

Repeated deploy changes nothing
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes

Apply deletes the bridge removed from the topology
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${no-bridge-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    deleted nodes
    Should Contain    ${output}    Deleted bridge
    Bridge Should Not Exist    ${bridge-name}
    Host Interface Should Not Exist    n1-e1

Apply deletes the forwarding rules of the removed bridge
    Skip If    '${runtime}' != 'docker'
    ${count} =    Forwarding Rule Count    ${bridge-name}
    Should Be Equal As Integers    ${count}    0

Apply creates the bridge added to the topology
    ${n1_before} =    Node Runtime Identity    n1
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    added nodes
    Bridge Should Be Created By Containerlab    ${bridge-name}
    Host Interface Should Be Attached To Bridge    n1-e1    ${bridge-name}
    ${n1_after} =    Node Runtime Identity    n1
    Should Be Equal As Strings    ${n1_after}    ${n1_before}

Dry run plans to create a bridge deleted outside containerlab
    ${rc}    ${output} =    Run And Return Rc And Output    sudo ip link del ${bridge-name}
    Should Be Equal As Integers    ${rc}    0
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars} --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    added nodes
    Should Contain    ${output}    ${bridge-name}
    Bridge Should Not Exist    ${bridge-name}

Apply creates a bridge deleted outside containerlab
    ${n1_before} =    Node Runtime Identity    n1
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Created bridge
    Bridge Should Be Created By Containerlab    ${bridge-name}
    Host Interface Should Be Attached To Bridge    n1-e1    ${bridge-name}
    ${n1_after} =    Node Runtime Identity    n1
    Should Be Equal As Strings    ${n1_after}    ${n1_before}

Apply attaches to a bridge created outside containerlab
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${user-bridge-vars}
    Should Be Equal As Integers    ${rc}    0
    Host Interface Should Be Attached To Bridge    n1-e2    ${user-bridge-name}
    Bridge Should Be Left Untouched    ${user-bridge-name}
    Bridge Should Be Up    ${user-bridge-name}

Destroy deletes only the bridge containerlab created
    ${rc}    ${output} =    Run Clab Command
    ...    destroy -t ${CURDIR}/${topo} --vars ${CURDIR}/${user-bridge-vars} --cleanup
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Deleted bridge
    Bridge Should Not Exist    ${bridge-name}
    Bridge Should Be Left Untouched    ${user-bridge-name}
    Host Interface Should Not Exist    n1-e2

Destroy deletes the forwarding rules of the bridge
    Skip If    '${runtime}' != 'docker'
    ${count} =    Forwarding Rule Count    ${bridge-name}
    Should Be Equal As Integers    ${count}    0


*** Keywords ***
Setup
    Set Runtime Exec Command
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Run    sudo ip link del ${bridge-name}
    Run    sudo ip link del ${user-bridge-name}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip link add name ${user-bridge-name} type bridge
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Teardown
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Run    sudo ip link del ${bridge-name}
    Run    sudo ip link del ${user-bridge-name}
