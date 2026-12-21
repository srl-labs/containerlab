*** Comments ***
This suite verifies declarative ipv4/ipv6 link addressing for linux nodes across deploy,
--skip-post-deploy, stop/start/restart, and live clab apply reconciliation.


*** Settings ***
Library             OperatingSystem
Resource            ../common.robot

Suite Setup         Setup Suite
Suite Teardown      Teardown Suite


*** Variables ***
${lab-name}                 linux-link-ip
${topo}                     25-linux-link-ip.clab.yml
${applied-topo}             25-linux-link-ip.applied.clab.yml
${runtime}                  docker
${runtime-cli-exec-cmd}     docker exec


*** Test Cases ***
Deploy with skip-post-deploy skips link IP configuration
    ${rc}    ${output} =    Run Clab Command
    ...    deploy --skip-post-deploy -t ${CURDIR}/${topo}
    Should Be Equal As Integers    ${rc}    0

    ${addr} =    Show Interface Addresses    l1    eth1
    Should Not Contain    ${addr}    192.168.0.1/24
    Should Not Contain    ${addr}    2001:db8:1::1/64

    ${rc}    ${output} =    Run Clab Command
    ...    destroy -t ${CURDIR}/${topo} --cleanup
    Should Be Equal As Integers    ${rc}    0

Deploy ${lab-name} lab
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo}
    Should Be Equal As Integers    ${rc}    0

Verify brief dual-stack link addresses
    ${l1_eth1} =    Show Interface Addresses    l1    eth1
    Should Contain    ${l1_eth1}    192.168.0.1/24
    Should Contain    ${l1_eth1}    2001:db8:1::1/64

    ${l2_eth1} =    Show Interface Addresses    l2    eth1
    Should Contain    ${l2_eth1}    192.168.0.2/24
    Should Contain    ${l2_eth1}    2001:db8:1::2/64

Verify single-sided brief link addresses
    ${l1_eth2} =    Show Interface Addresses    l1    eth2
    Should Contain    ${l1_eth2}    192.168.2.1/24
    Should Not Contain    ${l1_eth2}    2001:db8:2::

    ${l2_eth2} =    Show Interface Addresses    l2    eth2
    Should Not Contain    ${l2_eth2}    192.168.2.
    Should Contain    ${l2_eth2}    2001:db8:2::2/64

Verify extended veth and dummy link addresses
    ${l1_eth3} =    Show Interface Addresses    l1    eth3
    Should Contain    ${l1_eth3}    192.168.3.1/24
    Should Contain    ${l1_eth3}    2001:db8:3::1/64

    # eth3/1 is mapped to altname eth3-1 on Linux
    ${l2_eth3} =    Show Interface Addresses    l2    eth3-1
    Should Contain    ${l2_eth3}    192.168.3.2/24
    Should Contain    ${l2_eth3}    2001:db8:3::2/64

    ${l1_eth4} =    Show Interface Addresses    l1    eth4
    Should Contain    ${l1_eth4}    10.10.10.1/32

Verify extended veth-stitch, host, mgmt-net, macvlan, vxlan, and vxlan-stitch link addresses
    ${l1_eth6} =    Show Interface Addresses    l1    eth6
    Should Contain    ${l1_eth6}    192.168.6.1/24
    Should Contain    ${l1_eth6}    2001:db8:6::1/64
    ${l2_eth6} =    Show Interface Addresses    l2    eth6
    Should Contain    ${l2_eth6}    192.168.6.2/24
    Should Contain    ${l2_eth6}    2001:db8:6::2/64
    Wait Until Keyword Succeeds    10s    1s    Ping Should Succeed    l1    192.168.6.2
    Wait Until Keyword Succeeds    10s    1s    Ping6 Should Succeed    l1    2001:db8:6::2

    ${l1_eth7} =    Show Interface Addresses    l1    eth7
    Should Contain    ${l1_eth7}    192.168.7.1/24
    Should Contain    ${l1_eth7}    2001:db8:7::1/64

    ${l1_eth8} =    Show Interface Addresses    l1    eth8
    Should Contain    ${l1_eth8}    192.168.8.1/24
    Should Contain    ${l1_eth8}    2001:db8:8::1/64

    ${l1_eth9} =    Show Interface Addresses    l1    eth9
    Should Contain    ${l1_eth9}    192.168.9.1/24
    Should Contain    ${l1_eth9}    2001:db8:9::1/64

    ${l1_eth10} =    Show Interface Addresses    l1    eth10
    Should Contain    ${l1_eth10}    192.168.11.1/24

    ${l2_eth10} =    Show Interface Addresses    l2    eth10
    Should Contain    ${l2_eth10}    192.168.12.1/24
    Should Contain    ${l2_eth10}    2001:db8:12::1/64

Verify IPv4 and IPv6 connectivity and post-IP exec route
    Wait Until Keyword Succeeds    10s    1s    Ping Should Succeed    l1    192.168.0.2
    Wait Until Keyword Succeeds    10s    1s    Ping6 Should Succeed    l1    2001:db8:1::2
    Wait Until Keyword Succeeds    10s    1s    Ping Should Succeed    l1    192.168.3.2

    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime-cli-exec-cmd} clab-${lab-name}-l1 ip route show 198.51.100.0/24
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    198.51.100.0/24 via 192.168.0.2

Verify link IPs and exec routes survive node restart
    ${rc}    ${output} =    Run Clab Command
    ...    restart -t ${CURDIR}/${topo} --node l1
    Should Be Equal As Integers    ${rc}    0

    ${l1_eth1} =    Show Interface Addresses    l1    eth1
    Should Contain    ${l1_eth1}    192.168.0.1/24
    Should Contain    ${l1_eth1}    2001:db8:1::1/64
    Wait Until Keyword Succeeds    10s    1s    Ping Should Succeed    l1    192.168.0.2
    Wait Until Keyword Succeeds    10s    1s    Ping6 Should Succeed    l1    2001:db8:1::2

    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime-cli-exec-cmd} clab-${lab-name}-l1 ip route show 198.51.100.0/24
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    198.51.100.0/24 via 192.168.0.2

Verify link IPs survive node stop and start
    ${rc}    ${output} =    Run Clab Command
    ...    stop -t ${CURDIR}/${topo} --node l2
    Should Be Equal As Integers    ${rc}    0
    ${rc}    ${output} =    Run Clab Command
    ...    start -t ${CURDIR}/${topo} --node l2
    Should Be Equal As Integers    ${rc}    0

    ${l2_eth1} =    Show Interface Addresses    l2    eth1
    Should Contain    ${l2_eth1}    192.168.0.2/24
    Should Contain    ${l2_eth1}    2001:db8:1::2/64
    ${l2_eth3} =    Show Interface Addresses    l2    eth3-1
    Should Contain    ${l2_eth3}    192.168.3.2/24
    Wait Until Keyword Succeeds    10s    1s    Ping Should Succeed    l1    192.168.0.2
    Wait Until Keyword Succeeds    10s    1s    Ping6 Should Succeed    l1    2001:db8:1::2

Verify live apply updates, removes, and adds link IPs while preserving manual IPs
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime-cli-exec-cmd} clab-${lab-name}-l1 ip addr add 10.99.99.1/32 dev eth1
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

    ${rc}    ${output} =    Run Clab Command
    ...    apply -t ${CURDIR}/${applied-topo}
    Should Be Equal As Integers    ${rc}    0

    ${l1_eth1} =    Show Interface Addresses    l1    eth1
    Should Not Contain    ${l1_eth1}    192.168.0.1/24
    Should Contain    ${l1_eth1}    192.168.10.1/24
    Should Contain    ${l1_eth1}    2001:db8:1::1/64
    Should Contain    ${l1_eth1}    10.99.99.1/32

    ${l1_eth2} =    Show Interface Addresses    l1    eth2
    Should Not Contain    ${l1_eth2}    192.168.2.1/24

    ${l1_eth5} =    Show Interface Addresses    l1    eth5
    Should Contain    ${l1_eth5}    192.168.5.1/24
    ${l2_eth5} =    Show Interface Addresses    l2    eth5
    Should Contain    ${l2_eth5}    192.168.5.2/24

    Wait Until Keyword Succeeds    10s    1s    Ping Should Succeed    l1    192.168.10.2
    Wait Until Keyword Succeeds    10s    1s    Ping Should Succeed    l1    192.168.5.2


*** Keywords ***
Setup Suite
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Run    sudo ip link add dev clab-lip-mv type dummy
    Run    sudo ip link set dev clab-lip-mv up

Teardown Suite
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Run    sudo ip link del dev clab-lip-mv

Run Clab Command
    [Arguments]    ${args}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} --runtime ${runtime} ${args} 2>&1
    Log    ${output}
    RETURN    ${rc}    ${output}

Show Interface Addresses
    [Arguments]    ${node}    ${iface}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime-cli-exec-cmd} clab-${lab-name}-${node} ip addr show dev ${iface}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    RETURN    ${output}

Ping Should Succeed
    [Arguments]    ${node}    ${target}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime-cli-exec-cmd} clab-${lab-name}-${node} ping -c 1 -W 2 ${target}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Ping6 Should Succeed
    [Arguments]    ${node}    ${target}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime-cli-exec-cmd} clab-${lab-name}-${node} ping -6 -c 1 -W 2 ${target}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
