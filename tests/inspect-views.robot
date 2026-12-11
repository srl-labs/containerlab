*** Settings ***
Documentation       Keywords that check which containers the deploy summary and inspect list.
...                 The importing suite sets ${lab-name}, ${topo} and ${runtime}, and passes names
...                 sorted, space separated and without the clab-${lab-name}- prefix.

Library             OperatingSystem
Library             Process
Resource            common.robot


*** Variables ***
${deploy-out}       ${TEMPDIR}/${lab-name}-deploy.out


*** Keywords ***
Deploy Lab Keeping Summary
    ${result} =    Process.Run Process
    ...    ${CLAB_BIN} --runtime ${runtime} deploy -t ${topo}
    ...    shell=True    stdout=${deploy-out}
    Log    ${result.stderr}
    Should Be Equal As Integers    ${result.rc}    0

Destroy Lab
    Run    ${CLAB_BIN} --runtime ${runtime} destroy -t ${topo} --cleanup

Lab Should Run
    [Arguments]    ${expected}
    ${names} =    Names In    ${runtime} ps --filter label=containerlab=${lab-name} --format '{{.Names}}'
    Should Be Equal As Strings    ${names}    ${expected}

Deploy Summary Should List
    [Arguments]    ${expected}
    ${names} =    Names In    cat ${deploy-out}
    Should Be Equal As Strings    ${names}    ${expected}

Inspect Should List
    [Documentation]    Checks the table, csv and json output for every way of selecting the lab.
    [Arguments]    ${expected}    ${flags}=${EMPTY}
    FOR    ${selector}    IN    -t ${topo}    --name ${lab-name}    --all
        FOR    ${format}    IN    table    csv
            ${names} =    Names In
            ...    ${CLAB_BIN} --runtime ${runtime} inspect ${selector} ${flags} -f ${format}
            Should Be Equal As Strings    ${names}    ${expected}    ${selector} ${flags} -f ${format}
        END
        ${names} =    JSON Names In    inspect ${selector} ${flags} -f json    .name
        Should Be Equal As Strings    ${names}    ${expected}    ${selector} ${flags} -f json
    END

Inspect Details Should List
    [Arguments]    ${expected}
    FOR    ${selector}    IN    -t ${topo}    --name ${lab-name}    --all
        ${names} =    JSON Names In    inspect ${selector} --details    .Names[0]
        Should Be Equal As Strings    ${names}    ${expected}    ${selector} --details
    END

Logical Node Should Carry Holder Address
    [Arguments]    ${node}    ${holder}
    ${rc}    ${want} =    Run Checked Pipeline
    ...    ${runtime} inspect clab-${lab-name}-${holder} | jq -r '.[0].NetworkSettings.Networks[].IPAddress'
    Should Not Be Empty    ${want}
    ${rc}    ${got} =    Run Checked Pipeline
    ...    ${CLAB_BIN} --runtime ${runtime} inspect -t ${topo} -f json | jq -r '.["${lab-name}"][] | select(.name == "clab-${lab-name}-${node}") | .ipv4_address | split("/")[0]'
    Should Be Equal As Strings    ${got}    ${want}

Inspect Should Show Netns
    [Documentation]    Checks that the node runs in the network namespace of the holder in the
    ...    wide json output for every way of selecting the lab, and in the wide table and csv output.
    [Arguments]    ${node}    ${holder}
    FOR    ${selector}    IN    -t ${topo}    --name ${lab-name}    --all
        ${rc}    ${netns} =    Run Checked Pipeline
        ...    ${CLAB_BIN} --runtime ${runtime} inspect ${selector} --wide -f json | jq -r '.["${lab-name}"][] | select(.name == "clab-${lab-name}-${node}") | .netns'
        Should Be Equal As Strings    ${netns}    clab-${lab-name}-${holder}    ${selector} --wide -f json
    END
    ${rc}    ${netns} =    Run Checked Pipeline
    ...    ${CLAB_BIN} --runtime ${runtime} inspect -t ${topo} --wide -f csv | awk -F, '$4 == "clab-${lab-name}-${node}" { print $NF }'
    Should Be Equal As Strings    ${netns}    clab-${lab-name}-${holder}    --wide -f csv
    ${rc}    ${output} =    Run Checked Pipeline
    ...    ${CLAB_BIN} --runtime ${runtime} inspect -t ${topo} --wide --containers
    Should Match Regexp    ${output}    clab-${lab-name}-${node} .*│ clab-${lab-name}-${holder} +│
    Should Contain    ${output}    clab-${lab-name}-${holder} (holder)
    ${rc}    ${mode} =    Run Checked Pipeline
    ...    ${CLAB_BIN} --runtime ${runtime} inspect -t ${topo} --details | jq -r '.["${lab-name}"][] | select(.Names[0] == "clab-${lab-name}-${node}") | .NetworkMode'
    Should Be Equal As Strings    ${mode}    container:clab-${lab-name}-${holder}    --details

Inspect Should Not Show Netns Without Wide Flag
    [Documentation]    The netns column is a wide column of the table and csv output and the
    ...    netns field a wide field of the json output.
    FOR    ${selector}    IN    -t ${topo}    --name ${lab-name}    --all
        FOR    ${format}    IN    table    csv    json
            ${rc}    ${output} =    Run Checked Pipeline
            ...    ${CLAB_BIN} --runtime ${runtime} inspect ${selector} --containers -f ${format}
            Should Not Contain    ${output}    Netns    ${selector} -f ${format}
            Should Not Contain    ${output}    ,netns    ${selector} -f ${format}
            Should Not Contain    ${output}    "netns"    ${selector} -f ${format}
        END
    END

Names In
    [Documentation]    Returns the lab container names printed by the command,
    ...    one per occurrence so that a node listed twice is detected.
    [Arguments]    ${command}
    ${rc}    ${names} =    Run Checked Pipeline
    ...    ${command} | grep -oE 'clab-${lab-name}-[A-Za-z0-9-]+' | sed 's/^clab-${lab-name}-//' | sort | paste -sd' '
    RETURN    ${names}

JSON Names In
    [Arguments]    ${args}    ${field}
    ${rc}    ${names} =    Run Checked Pipeline
    ...    ${CLAB_BIN} --runtime ${runtime} ${args} | jq -r '.["${lab-name}"][] | ${field}' | sed 's/^clab-${lab-name}-//' | sort | paste -sd' '
    RETURN    ${names}
