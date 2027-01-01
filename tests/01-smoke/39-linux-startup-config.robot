*** Comments ***
This suite verifies that a linux node renders its startup-config and bind-mounts the result
read-only at startup-config-path: on a fresh deployment in a clean lab directory, on
--reconfigure, on repeated deploys, and when the template changes under
enforce-startup-config. It also covers the values the kind rejects.


*** Settings ***
Documentation       linux kind startup-config-path rendering and bind mount
...                 https://github.com/srl-labs/containerlab/issues/3621

Library             OperatingSystem
Library             Process
Resource            ../common.robot
Resource            ../bridges.robot

Suite Setup         Setup
Suite Teardown      Teardown


*** Variables ***
${lab-name}                  linux-startup-config
${topo}                      39-linux-startup-config.clab.yml
${initial-vars}              39-linux-startup-config.vars.initial.yml
${kept-vars}                 39-linux-startup-config.vars.kept.yml
${ignored-vars}              39-linux-startup-config.vars.ignored.yml
${enforce-vars}              39-linux-startup-config.vars.enforce.yml
${relative-topo}             39-linux-startup-config.relative.clab.yml
${no-config-topo}            39-linux-startup-config.no-config.clab.yml
${other-kind-topo}           39-linux-startup-config.other-kind.clab.yml
${runtime}                   docker
${app1-config}               /config/app.json
${app2-config}               /etc/app/app.json


*** Test Cases ***
A fresh deploy renders the config and mounts it read-only
    Lab Directory Should Not Exist
    Deploy With Vars    ${initial-vars}
    Config Should Be Rendered And Mounted    app1    ${app1-config}    app1    lab-token
    Config Should Be Rendered And Mounted    app2    ${app2-config}    app2    other-token

A linux node without startup-config-path is unchanged
    ${mounts} =    Show Node Mounts    plain
    Should Be Equal As Strings    ${mounts}    []

A repeated deploy changes nothing
    ${rc}    ${output} =    Deploy With Vars    ${initial-vars}
    Should Contain    ${output}    no changes

The rendered config is kept without enforce-startup-config
    # a changed template alone does not rewrite a config that is already in the lab directory
    Deploy With Vars    ${kept-vars}    --reconfigure=true
    Config Should Be Rendered And Mounted    app1    ${app1-config}    app1    kept
    Deploy With Vars    ${ignored-vars}
    Config Should Be Rendered And Mounted    app1    ${app1-config}    app1    kept

Enforce-startup-config re-renders a config that is already on disk
    # the node is recreated for the changed command, and the enforcing topology rewrites the
    # config the lab directory already holds
    Deploy With Vars    ${enforce-vars}
    Config Should Be Rendered And Mounted    app1    ${app1-config}    app1    enforced

A relative startup-config-path is rejected at validate time
    ${rc}    ${output} =    Run Clab Command    validate -t ${CURDIR}/${relative-topo}
    Should Not Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    must be an absolute path inside the container

A startup-config-path without a startup-config is rejected at validate time
    ${rc}    ${output} =    Run Clab Command    validate -t ${CURDIR}/${no-config-topo}
    Should Not Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    startup-config-path needs a startup-config

A startup-config-path on another kind is rejected at validate time
    ${rc}    ${output} =    Run Clab Command    validate -t ${CURDIR}/${other-kind-topo}
    Should Not Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    does not support key "startup-config-path"

The lab runtime rejects a startup-config-path it cannot mount
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} validate -t ${CURDIR}/${topo} --runtime c9s 2>&1
    Log    ${output}
    Should Not Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    startup-config-path


*** Keywords ***
Setup
    Set Runtime Exec Command
    Run Clab Command    destroy -t ${CURDIR}/${topo} --cleanup

Teardown
    Run Clab Command    destroy -t ${CURDIR}/${topo} --cleanup

Deploy With Vars
    [Documentation]    Deploys the suite topology with the given vars file, returning the
    ...    command result. Extra arguments go onto the command line as given.
    [Arguments]    ${vars_file}    ${extra}=${EMPTY}
    ${rc}    ${output} =    Run Clab Command
    ...    deploy -t ${CURDIR}/${topo} --vars ${CURDIR}/${vars_file} ${extra}
    Should Be Equal As Integers    ${rc}    0
    RETURN    ${rc}    ${output}

Lab Directory Should Not Exist
    Directory Should Not Exist    ${CURDIR}/clab-${lab-name}

Show Node Mounts
    [Documentation]    The mounts of a node container as docker reports them.
    [Arguments]    ${node}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo docker inspect clab-${lab-name}-${node} --format '{{json .Mounts}}'
    Should Be Equal As Integers    ${rc}    0
    RETURN    ${output}

Config Should Be Rendered And Mounted
    [Documentation]    The node's container has the rendered config at the path the topology
    ...    chose, mounted from the lab directory, read-only.
    [Arguments]    ${node}    ${path}    ${expected-name}    ${expected-token}
    ${mounts} =    Show Node Mounts    ${node}
    Should Contain    ${mounts}    "Destination":"${path}"
    Should Contain    ${mounts}    "Mode":"ro"
    Should Contain    ${mounts}    clab-${lab-name}/${node}/startup-config

    ${rc}    ${content} =    Run And Return Rc And Output
    ...    ${runtime-cli-exec} clab-${lab-name}-${node} cat ${path}
    Should Be Equal As Integers    ${rc}    0
    ${expected} =    Catenate    SEPARATOR=
    ...    {"name": "${expected-name}", "token": "${expected-token}"}
    Should Contain    ${content}    ${expected}

    # the mount is read-only
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${runtime-cli-exec} clab-${lab-name}-${node} sh -c 'echo x >> ${path}' 2>&1
    Should Not Be Equal As Integers    ${rc}    0
