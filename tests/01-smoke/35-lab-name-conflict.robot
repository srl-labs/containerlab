*** Comments ***
A running lab is identified by its name. This suite checks that a topology file can not take
over a lab that another topology file deployed with the same name, and that a changed lab
directory of the same topology file is reported as such.


*** Settings ***
Library             OperatingSystem
Library             Process
Resource            ../common.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-name}         lab-name-conflict
${runtime}          docker
${topo-dir}         ${CURDIR}/35-lab-name-conflict
${first-topo}       ${topo-dir}/first/lab.clab.yml
${second-topo}      ${topo-dir}/second/lab.clab.yml
# lab directory base that differs from the default one, the topology file directory
${labdir-base}      /tmp/clab-tests/35-lab-name-conflict


*** Test Cases ***
Deploy the first topology file
    ${rc}    ${output} =    Run Clab Command    deploy -t ${first-topo}
    Should Be Equal As Integers    ${rc}    0
    Node Should Be Running    a
    Node Should Be Running    b
    ${a} =    Node Runtime Identity    a
    ${b} =    Node Runtime Identity    b
    Set Suite Variable    ${a-identity}    ${a}
    Set Suite Variable    ${b-identity}    ${b}

Deploy of another topology file with the same lab name is refused
    ${rc}    ${output} =    Run Clab Command    deploy -t ${second-topo}
    Should Not Be Equal As Integers    ${rc}    0
    Error Should Contain    ${output}    "${lab-name}" is already deployed from
    Error Should Contain    ${output}    first/lab.clab.yml
    Error Should Contain    ${output}    destroy it first or use a different lab name
    # reconfigure does not replace the other lab, so it must not be suggested
    Error Should Not Contain    ${output}    --reconfigure
    First Lab Should Be Untouched

Dry-run of another topology file with the same lab name is refused
    ${rc}    ${output} =    Run Clab Command    deploy -t ${second-topo} --dry-run
    Should Not Be Equal As Integers    ${rc}    0
    Error Should Contain    ${output}    "${lab-name}" is already deployed from
    First Lab Should Be Untouched

Apply of another topology file with the same lab name is refused
    ${rc}    ${output} =    Run Clab Command    apply -t ${second-topo}
    Should Not Be Equal As Integers    ${rc}    0
    Error Should Contain    ${output}    "${lab-name}" is already deployed from
    First Lab Should Be Untouched

Reconfigure with another topology file with the same lab name is refused
    # the second topology file defines node a as well: reconfigure must not destroy that
    # node of the first lab before it fails on the first lab's node b
    ${rc}    ${output} =    Run Clab Command    deploy -t ${second-topo} --reconfigure
    Should Not Be Equal As Integers    ${rc}    0
    Error Should Contain    ${output}    "${lab-name}" is already deployed from
    Error Should Contain    ${output}    first/lab.clab.yml
    Error Should Contain    ${output}    --reconfigure does not replace them
    First Lab Should Be Untouched

First topology file still reconciles its lab
    ${rc}    ${output} =    Run Clab Command    deploy -t ${first-topo}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    deleted nodes
    Should Not Contain    ${output}    added nodes
    First Lab Should Be Untouched

Deploy with a changed lab directory is refused
    ${rc}    ${output} =    Run Clab Command In Other Lab Dir    deploy -t ${first-topo}
    Should Not Be Equal As Integers    ${rc}    0
    Error Should Contain    ${output}    "${lab-name}" is already deployed from this topology file
    Error Should Contain    ${output}    ${labdir-base}/clab-${lab-name}
    Error Should Contain    ${output}    use --reconfigure to destroy and redeploy it
    First Lab Should Be Untouched

Reconfigure with a changed lab directory redeploys the lab
    ${rc}    ${output} =    Run Clab Command In Other Lab Dir
    ...    deploy -t ${first-topo} --reconfigure
    Should Be Equal As Integers    ${rc}    0
    Node Should Be Running    a
    Node Should Be Running    b
    ${a} =    Node Runtime Identity    a
    ${b} =    Node Runtime Identity    b
    Should Not Be Equal As Strings    ${a}    ${a-identity}
    Should Not Be Equal As Strings    ${b}    ${b-identity}
    Directory Should Exist    ${labdir-base}/clab-${lab-name}
    Set Suite Variable    ${a-identity}    ${a}
    Set Suite Variable    ${b-identity}    ${b}

Lab reconciles from the changed lab directory
    ${rc}    ${output} =    Run Clab Command In Other Lab Dir    deploy -t ${first-topo}
    Should Be Equal As Integers    ${rc}    0
    Should Not Contain    ${output}    deleted nodes
    Should Not Contain    ${output}    added nodes
    First Lab Should Be Untouched


*** Keywords ***
Setup
    Cleanup
    Create Directory    ${labdir-base}

Teardown
    Cleanup

Cleanup
    Run Clab Command    destroy --name ${lab-name} --cleanup
    Run    sudo rm -rf ${labdir-base} ${topo-dir}/first/clab-${lab-name} ${topo-dir}/second/clab-${lab-name}

Run Clab Command
    [Arguments]    ${args}    ${env}=${EMPTY}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${env} ${CLAB_BIN} --runtime ${runtime} ${args} 2>&1
    Log    ${output}
    RETURN    ${rc}    ${output}

Run Clab Command In Other Lab Dir
    [Arguments]    ${args}
    ${rc}    ${output} =    Run Clab Command    ${args}    CLAB_LABDIR_BASE=${labdir-base}
    RETURN    ${rc}    ${output}

Error Should Contain
    [Documentation]    Checks the text of an error message. Containerlab wraps long error
    ...    messages, also within a path, so whitespace is left out of the comparison.
    [Arguments]    ${output}    ${text}
    ${output} =    Evaluate    "".join($output.split())
    ${text} =    Evaluate    "".join($text.split())
    Should Contain    ${output}    ${text}

Error Should Not Contain
    [Arguments]    ${output}    ${text}
    ${output} =    Evaluate    "".join($output.split())
    ${text} =    Evaluate    "".join($text.split())
    Should Not Contain    ${output}    ${text}

First Lab Should Be Untouched
    [Documentation]    Nodes of the first topology file keep running without a restart and no
    ...    node of the second topology file exists.
    ${a} =    Node Runtime Identity    a
    ${b} =    Node Runtime Identity    b
    Should Be Equal As Strings    ${a}    ${a-identity}
    Should Be Equal As Strings    ${b}    ${b-identity}
    Node Should Not Exist    x

Node Should Be Running
    [Arguments]    ${node}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${runtime} inspect -f '{{.State.Status}}' clab-${lab-name}-${node}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Match Regexp    ${output}    (?im)^running\\s*$

Node Should Not Exist
    [Arguments]    ${node}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${runtime} inspect -f '{{.State.Status}}' clab-${lab-name}-${node}
    Log    ${output}
    Should Not Be Equal As Integers    ${rc}    0

Node Runtime Identity
    [Arguments]    ${node}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${runtime} inspect -f '{{.State.Pid}} {{.State.StartedAt}}' clab-${lab-name}-${node}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    RETURN    ${output}
