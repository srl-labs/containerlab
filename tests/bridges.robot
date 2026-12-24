*** Settings ***
Documentation       Keywords of the bridge lifecycle suites. They expect the suite variables
...                 ${runtime} and, for container commands, ${runtime-cli-exec}.

Library             OperatingSystem


*** Keywords ***
Set Runtime Exec Command
    IF    '${runtime}' == 'podman'
        Set Suite Variable    ${runtime-cli-exec}    sudo podman exec
    ELSE
        Set Suite Variable    ${runtime-cli-exec}    sudo docker exec
    END

Run Clab Command
    [Arguments]    ${args}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} --runtime ${runtime} ${args} 2>&1
    Log    ${output}
    RETURN    ${rc}    ${output}

Bridge Should Not Exist
    [Arguments]    ${bridge}
    ${rc}    ${output} =    Run And Return Rc And Output    ip link show ${bridge}
    Log    ${output}
    Should Not Be Equal As Integers    ${rc}    0

Bridge Should Be Created By Containerlab
    [Documentation]    The bridge exists, is up and carries the marks of a bridge containerlab
    ...    created and a lab uses.
    [Arguments]    ${bridge}
    ${rc}    ${output} =    Run And Return Rc And Output    ip -d link show ${bridge}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    ,UP
    Should Contain    ${output}    alias containerlab:bridge
    Should Contain    ${output}    altname clab-u-

Bridge Should Be Up
    [Documentation]    The bridge exists and is administratively up.
    [Arguments]    ${bridge}
    ${rc}    ${output} =    Run And Return Rc And Output    ip -d link show ${bridge}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    ,UP

Bridge Should Be Left Untouched
    [Documentation]    The bridge created outside containerlab exists and has no containerlab marks.
    [Arguments]    ${bridge}
    ${rc}    ${output} =    Run And Return Rc And Output    ip -d link show ${bridge}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    containerlab:bridge
    Should Not Contain    ${output}    clab-u-

Bridge Lab Users Should Be
    [Documentation]    The number of labs recorded as users of a bridge containerlab created.
    [Arguments]    ${bridge}    ${users}
    ${output} =    Run    ip -d link show ${bridge} | grep -c "altname clab-u-"
    Log    ${output}
    Should Be Equal As Integers    ${output}    ${users}

Host Interface Should Be Attached To Bridge
    [Arguments]    ${interface}    ${bridge}
    ${rc}    ${output} =    Run And Return Rc And Output    ip link show ${interface}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    master ${bridge}
    Should Contain    ${output}    state UP

Bridge Port Group Forward Mask Should Be
    [Documentation]    The group_fwd_mask of a port of a host bridge, which is 0x400d when the port
    ...    forwards layer 2 control frames and 0x0 when it does not.
    [Arguments]    ${interface}    ${mask}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    cat /sys/class/net/${interface}/brport/group_fwd_mask
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Be Equal As Strings    ${output}    ${mask}

Mark Host Interface As Deployed By An Earlier Release
    [Documentation]    Replaces the ownership marker of a port of a host bridge node with the one
    ...    earlier releases gave it. That marker has no lab name, so the labs with a bridge node
    ...    of the same name share it. The names hashed into a marker are separated by a NUL byte.
    [Arguments]    ${interface}    ${lab}    ${node}
    ${scoped} =    Evaluate
    ...    "clab-o-" + hashlib.sha1(bytes(1).join([b"${lab}", b"${node}", b"${interface}"])).hexdigest()[:16]
    ...    modules=hashlib
    ${unscoped} =    Evaluate
    ...    "clab-o-" + hashlib.sha1(bytes(1).join([b"${node}", b"${interface}"])).hexdigest()[:16]
    ...    modules=hashlib
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ip link property del dev ${interface} altname ${scoped} && sudo ip link property add dev ${interface} altname ${unscoped}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Host Interface Should Not Exist
    [Arguments]    ${interface}
    ${rc}    ${output} =    Run And Return Rc And Output    ip link show ${interface}
    Log    ${output}
    Should Not Be Equal As Integers    ${rc}    0

Forwarding Rule Count
    [Documentation]    The number of iptables and nftables rules that name the bridge.
    [Arguments]    ${bridge}
    ${output} =    Run
    ...    (sudo iptables -S; sudo ip6tables -S; sudo nft list ruleset) 2>/dev/null | grep -c -w "${bridge}"
    Log    ${output}
    RETURN    ${output}

Node Runtime Identity
    [Documentation]    The PID and start time of the container of a node, which change when it
    ...    is recreated or restarted.
    [Arguments]    ${node}    ${lab}=${lab-name}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} inspect -f '{{.State.Pid}} {{.State.StartedAt}}' clab-${lab}-${node}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    RETURN    ${output}

Ping From Node
    [Arguments]    ${node}    ${address}    ${lab}=${lab-name}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${runtime-cli-exec} clab-${lab}-${node} ping -c 2 -W 2 ${address}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    0% packet loss
