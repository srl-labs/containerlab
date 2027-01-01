*** Comments ***
This suite checks that destroy also deletes the nodes that were removed from the topology file
after the lab was deployed.


*** Settings ***
Library             OperatingSystem
Library             Process
Resource            ../common.robot

Test Setup          Deploy Lab With Nodes A And B
Suite Teardown      Cleanup


*** Variables ***
${runtime}      docker
${lab-name}     destroy-removed-nodes
${topo-dir}     /tmp/clab-tests/02-destroy-removed-nodes
${topo}         ${topo-dir}/lab.clab.yml


*** Test Cases ***
Destroy by the topology file deletes the removed node
    Write Topology    a
    Run Clab Command    destroy -t ${topo}
    Lab Should Have Nodes    @{EMPTY}

Destroy with cleanup deletes the removed node and the lab directory
    Write Topology    a
    Run Clab Command    destroy -t ${topo} --cleanup
    Lab Should Have Nodes    @{EMPTY}
    Should Not Exist    ${topo-dir}/clab-${lab-name}

Destroy by the lab name deletes the removed node
    Write Topology    a
    Run Clab Command    destroy --name ${lab-name}
    Lab Should Have Nodes    @{EMPTY}

Destroy deletes the lab when all its nodes were replaced in the topology file
    Write Topology    c
    Run Clab Command    destroy -t ${topo}
    Lab Should Have Nodes    @{EMPTY}

Destroy with cleanup deletes the lab when the topology file defines no node
    Write Empty Topology
    Run Clab Command    destroy -t ${topo} --cleanup
    Lab Should Have Nodes    @{EMPTY}
    Should Not Exist    ${topo-dir}/clab-${lab-name}

Destroy with a node filter keeps the removed node
    Write Topology    a
    Run Clab Command    destroy -t ${topo} --node-filter a
    Lab Should Have Nodes    b

Reconfigure deletes the removed node
    Write Topology    a
    Run Clab Command    deploy -t ${topo} --reconfigure
    Lab Should Have Nodes    a


*** Keywords ***
Deploy Lab With Nodes A And B
    Cleanup
    Run Clab Command    deploy -t ${topo}
    Lab Should Have Nodes    a    b

Write Topology
    [Arguments]    @{nodes}
    ${content} =    Set Variable    name: ${lab-name}\ntopology:\n${SPACE*2}nodes:\n
    FOR    ${node}    IN    @{nodes}
        ${content} =    Catenate    SEPARATOR=
        ...    ${content}
        ...    ${SPACE*4}${node}:\n
        ...    ${SPACE*6}kind: linux\n
        ...    ${SPACE*6}image: alpine:3\n
        ...    ${SPACE*6}cmd: sleep infinity\n
    END
    Create File    ${topo}    ${content}

Write Empty Topology
    [Documentation]    Writes a topology file with an empty nodes section, as an editor emptying
    ...    the nodes of the file leaves it.
    Create File    ${topo}    name: ${lab-name}\ntopology:\n${SPACE*2}nodes: {}\n

Run Clab Command
    [Arguments]    ${args}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} --runtime ${runtime} ${args} 2>&1
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Lab Should Have Nodes
    [Arguments]    @{nodes}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} ps -a --filter label=containerlab=${lab-name} --format '{{.Names}}' | sort
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    ${found} =    Evaluate    $output.split()
    ${expected} =    Evaluate    [f"clab-${lab-name}-{n}" for n in $nodes]
    Should Be Equal    ${found}    ${expected}

Cleanup
    [Documentation]    Destroys the lab by the topology it was deployed from.
    Write Topology    a    b
    Run Clab Command    destroy -t ${topo} --cleanup
