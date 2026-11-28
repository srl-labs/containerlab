*** Settings ***
Library             OperatingSystem
Library             String
Resource            ../common.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-name}         35-host-exec-redeploy
${runtime}          docker
${topo}             35-host-exec-redeploy.clab.yml
${exec-log}         /tmp/clab-35-host-exec-redeploy.log


*** Test Cases ***
Deploy runs host exec
    [Documentation]    A fresh deployment must run the exec command of the host node.
    Run    rm -f ${exec-log}
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Executed command node=host
    ${lines} =    Count File Lines    ${exec-log}
    Should Be Equal As Integers    ${lines}    1

Destroy without cleanup keeps the state file
    [Documentation]    A destroy without --cleanup keeps the lab directory and its state
    ...    file so that IPAM allocations are reused on the next deploy.
    ${rc}    ${output} =    Run Clab Command    destroy -t ${CURDIR}/${topo}
    Should Be Equal As Integers    ${rc}    0
    File Should Exist    ${CURDIR}/clab-${lab-name}/.state.clab.yaml

Redeploy runs host exec again
    [Documentation]    GitHub issue 3643: after destroy + deploy the host node was
    ...    reconciled instead of deployed, so its exec command never ran.
    ${rc}    ${output} =    Run Clab Command    deploy -t ${CURDIR}/${topo}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Executed command node=host
    ${lines} =    Count File Lines    ${exec-log}
    Should Be Equal As Integers    ${lines}    2


*** Keywords ***
Setup
    Run Clab Command    destroy -t ${CURDIR}/${topo} --cleanup

Teardown
    Run Clab Command    destroy -t ${CURDIR}/${topo} --cleanup
    Run    rm -f ${exec-log}

Run Clab Command
    [Arguments]    ${args}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} --runtime ${runtime} ${args} 2>&1
    Log    ${output}
    RETURN    ${rc}    ${output}

Count File Lines
    [Arguments]    ${path}
    ${rc}    ${output} =    Run And Return Rc And Output    wc -l < ${path}
    Should Be Equal As Integers    ${rc}    0
    RETURN    ${output}
