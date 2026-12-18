*** Settings ***
Library             OperatingSystem
Library             Collections
Resource            ../common.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-name}             vxlan-apply
${runtime}              docker
${topo}                 04-vxlan-apply.clab.yml
${initial-vars}         04-vxlan-apply.vars.initial.yml
${change-params-vars}   04-vxlan-apply.vars.change-params.yml
${remove-links-vars}    04-vxlan-apply.vars.remove-links.yml
${remove-node-vars}     04-vxlan-apply.vars.remove-node.yml
${long-node}            some_very_long_node_name_l4


*** Test Cases ***
Deploy ${lab-name} lab
    ${rc}    ${output} =    Apply Topology    ${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Host Interface Should Exist    ve-l1_eth1
    Host Interface Should Exist    vx-l1_eth1
    Host Interface Should Exist    ve-l1_1-1-c3-1
    Host Interface Should Exist    vx-l1_1-1-c3-1
    Host Interface Should Exist    ve-${long-node}_e1-1
    Host Interface Should Exist    vx-${long-node}_e1-1
    Host Interface Should Exist    vx-l3_eth1
    Node Interface Should Exist    l1    eth1
    Node Interface Should Exist    l1    1-1-c3-1
    Node Interface Should Exist    ${long-node}    e1-1
    Node Interface Should Exist    l2    eth1
    Node Interface Should Exist    l2    1-1-c2-1
    Node Interface Should Exist    l2    eth9
    Host Interface Details Should Contain    vx-l1_eth1    srcport 15000 15001
    Host Interface Details Should Contain    vx-l1_eth1    dstport 14800

Dry-run of the unchanged topology reports no changes
    ${rc}    ${output} =    Apply Topology    ${initial-vars}    --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes
    Should Not Contain    ${output}    added links
    Should Not Contain    ${output}    deleted endpoints

Apply of the unchanged topology keeps the links
    ${stitch_before} =    Host Interface Indexes
    ...    ve-l1_eth1    vx-l1_eth1
    ...    ve-l1_1-1-c3-1    vx-l1_1-1-c3-1
    ...    ve-${long-node}_e1-1    vx-${long-node}_e1-1
    ${vxlan_before} =    Node Interface Index    l2    eth1
    ${vxlan_slash_before} =    Node Interface Index    l2    1-1-c2-1
    ${rc}    ${output} =    Apply Topology    ${initial-vars}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    Creating link
    Should Not Contain    ${output}    Deleting link endpoint
    ${stitch_after} =    Host Interface Indexes
    ...    ve-l1_eth1    vx-l1_eth1
    ...    ve-l1_1-1-c3-1    vx-l1_1-1-c3-1
    ...    ve-${long-node}_e1-1    vx-${long-node}_e1-1
    ${vxlan_after} =    Node Interface Index    l2    eth1
    ${vxlan_slash_after} =    Node Interface Index    l2    1-1-c2-1
    Should Be Equal    ${stitch_after}    ${stitch_before}
    Should Be Equal    ${vxlan_after}    ${vxlan_before}
    Should Be Equal    ${vxlan_slash_after}    ${vxlan_slash_before}

Dry-run reports changed vxlan parameters
    ${rc}    ${output} =    Apply Topology    ${change-params-vars}    --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Apply plan
    Should Contain    ${output}    host:vx-l1_eth1
    Should Contain    ${output}    l2:eth1
    Should Not Contain    ${output}    1/1/c3/1
    Should Not Contain    ${output}    ${long-node}:e1-1
    Host Interface Details Should Contain    vx-l1_eth1    vxlan id 501 remote 10.255.60.1

Apply changes vxlan parameters
    ${untouched_before} =    Host Interface Indexes
    ...    ve-l1_1-1-c3-1    vx-l1_1-1-c3-1
    ...    ve-${long-node}_e1-1    vx-${long-node}_e1-1
    ${rc}    ${output} =    Apply Topology    ${change-params-vars}
    Should Be Equal As Integers    ${rc}    0
    Host Interface Details Should Contain    vx-l1_eth1    vxlan id 601 remote 10.255.61.2
    Host Interface Details Should Contain    vx-l1_eth1    dstport 14801
    Host Interface Details Should Contain    vx-l1_eth1    srcport 15002 15003
    Host Interface Should Exist    ve-l1_eth1
    Node Interface Should Exist    l1    eth1
    Node Interface Details Should Contain    l2    eth1    vxlan id 604 remote 10.255.61.4
    ${untouched_after} =    Host Interface Indexes
    ...    ve-l1_1-1-c3-1    vx-l1_1-1-c3-1
    ...    ve-${long-node}_e1-1    vx-${long-node}_e1-1
    Should Be Equal    ${untouched_after}    ${untouched_before}

Apply of the changed parameters is idempotent
    ${rc}    ${output} =    Apply Topology    ${change-params-vars}    --dry-run
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    no changes

Apply removes links
    ${rc}    ${output} =    Apply Topology    ${remove-links-vars}
    Should Be Equal As Integers    ${rc}    0
    Host Interface Should Not Exist    ve-l1_1-1-c3-1
    Host Interface Should Not Exist    vx-l1_1-1-c3-1
    Host Interface Should Not Exist    ve-${long-node}_e1-1
    Host Interface Should Not Exist    vx-${long-node}_e1-1
    Node Interface Should Not Exist    l1    1-1-c3-1
    Node Interface Should Not Exist    ${long-node}    e1-1
    Node Interface Should Not Exist    l2    1-1-c2-1
    Node Interface Should Not Exist    l1    eth9
    Node Interface Should Not Exist    l2    eth9
    # the remaining links are not touched
    Host Interface Should Exist    ve-l1_eth1
    Host Interface Should Exist    vx-l1_eth1
    Node Interface Should Exist    l2    eth1
    # a veth link has no host interfaces to delete
    Should Not Contain    ${output}    host:ve-l1_eth9
    Should Not Contain    ${output}    host:vx-l1_eth9
    Should Not Contain    ${output}    host:ve-l2_eth9
    Should Not Contain    ${output}    host:vx-l2_eth9

Apply removes a node with a vxlan-stitch link
    Host Interface Should Exist    vx-l3_eth1
    ${rc}    ${output} =    Apply Topology    ${remove-node-vars}
    Should Be Equal As Integers    ${rc}    0
    Host Interface Should Not Exist    ve-l3_eth1
    Host Interface Should Not Exist    vx-l3_eth1
    Host Interface Should Exist    vx-l1_eth1

Destroy ${lab-name} lab and check VxLAN interfaces are removed
    # destroy with the topology as it was last applied: the links and the node
    # removed from it must be gone already
    ${rc}    ${output} =    Run Clab Command
    ...    destroy -t ${CURDIR}/${topo} --vars ${CURDIR}/${remove-node-vars} --cleanup
    Should Be Equal As Integers    ${rc}    0
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip -d link show type vxlan
    Log    ${output}
    Should Not Contain    ${output}    vx-l1_
    Should Not Contain    ${output}    vx-l3_
    Should Not Contain    ${output}    vx-${long-node}
    Should Not Contain    ${output}    10.255.60.
    Should Not Contain    ${output}    10.255.61.


*** Keywords ***
Setup
    # skipping this test suite for podman for now
    Skip If    '${runtime}' == 'podman'
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Remove Leftover Host Interfaces

Teardown
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Remove Leftover Host Interfaces

Remove Leftover Host Interfaces
    # host interfaces that a failed test case leaks would break the next run
    FOR    ${interface}    IN
    ...    vx-l1_eth1    vx-l1_1-1-c3-1    vx-${long-node}_e1-1    vx-l3_eth1
    ...    ve-l1_eth1    ve-l1_1-1-c3-1    ve-${long-node}_e1-1    ve-l3_eth1
        Run    sudo ip link delete ${interface}
    END

Run Clab Command
    [Arguments]    ${args}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} --runtime ${runtime} ${args} 2>&1
    Log    ${output}
    RETURN    ${rc}    ${output}

Apply Topology
    [Arguments]    ${vars_file}    ${extra_args}=${EMPTY}
    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${topo} --vars ${CURDIR}/${vars_file} ${extra_args}
    RETURN    ${rc}    ${output}

Host Interface Should Exist
    [Arguments]    ${interface}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip link show ${interface}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Host Interface Should Not Exist
    [Arguments]    ${interface}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip link show ${interface}
    Log    ${output}
    Should Not Be Equal As Integers    ${rc}    0

Host Interface Details Should Contain
    [Arguments]    ${interface}    ${expected}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip -d link show ${interface}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    ${expected}

Host Interface Indexes
    [Documentation]    Returns the kernel indexes of the interfaces; a recreated interface gets a new one.
    [Arguments]    @{interfaces}
    @{indexes} =    Create List
    FOR    ${interface}    IN    @{interfaces}
        ${rc}    ${output} =    Run And Return Rc And Output
        ...    sudo ip -o link show ${interface} | cut -d: -f1
        Log    ${output}
        Should Be Equal As Integers    ${rc}    0
        Should Not Be Empty    ${output}
        Append To List    ${indexes}    ${interface}=${output}
    END
    RETURN    ${indexes}

# node interfaces are looked up from the host: interfaces named by an altname
# only are not found by the busybox ip of the nodes

Node Interface Should Exist
    [Arguments]    ${node}    ${interface}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip -n clab-${lab-name}-${node} link show ${interface}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Node Interface Should Not Exist
    [Arguments]    ${node}    ${interface}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip -n clab-${lab-name}-${node} link show ${interface}
    Log    ${output}
    Should Not Be Equal As Integers    ${rc}    0

Node Interface Details Should Contain
    [Arguments]    ${node}    ${interface}    ${expected}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip -n clab-${lab-name}-${node} -d link show ${interface}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    ${expected}

Node Interface Index
    [Arguments]    ${node}    ${interface}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip -n clab-${lab-name}-${node} -o link show ${interface} | cut -d: -f1
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Not Be Empty    ${output}
    RETURN    ${output}
