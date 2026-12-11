*** Settings ***
Documentation       Integrated and distributed SR-SIM nodes deploy with their components, and the
...                 deploy summary and inspect list one logical node per topology node, while
...                 inspect --containers and --details list every container of the lab.

Library             OperatingSystem
Resource            ../ssh.robot
Resource            ../common.robot
Resource            ../srsim.robot
Resource            ../inspect-views.robot

Suite Teardown      Destroy SR-SIM Lab    ${CURDIR}/${lab-file-name}    ${runtime}


*** Variables ***
${lab-name}         srsim-integrated
${lab-file-name}    13-srsim-integrated.clab.yml
${topo}             ${CURDIR}/${lab-file-name}
${logical}          ixr-e2n ixr-r6-a sr-1s
${all}              ixr-e2n ixr-r6-a ixr-r6-b ixr-r6-netns sr-1s
${runtime}          docker
${gnmic_image}      ghcr.io/openconfig/gnmic:0.49.0
${gnmic_flags}      --username admin --password NokiaSros1! --values-only --insecure


*** Test Cases ***
Deploy ${lab-name} lab
    Deploy Lab Keeping Summary
    Check SR-SIM License    ${topo}    ${runtime}

Lab runs the components and netns holder next to the nodes
    Lab Should Run    ${all}

Deploy summary lists logical nodes
    Deploy Summary Should List    ${logical}

Inspect lists logical nodes
    Inspect Should List    ${logical}

Inspect with containers flag lists every container
    Inspect Should List    ${all}    --containers

Inspect with details flag lists every container
    Inspect Details Should List    ${all}

Logical SR-SIM node carries the holder management address
    Logical Node Should Carry Holder Address    ixr-r6-a    ixr-r6-netns

Inspect shows the network namespace of the SR-SIM node
    Inspect Should Show Netns    ixr-r6-a    ixr-r6-netns

Inspect shows the network namespace only with the wide flag
    Inspect Should Not Show Netns Without Wide Flag

Wait for 45s
    Sleep    45s    Let everything fully provision & come up

Check IXR-E2N card override is passed to the container
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} inspect clab-${lab-name}-ixr-e2n --format '{{range .Config.Env}}{{println .}}{{end}}'
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    NOKIA_SROS_CARD=cpm-ixr-e2n/imm4-sfp+4-sfp+

Check IXR-E2N equipped card matches the component
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-ixr-e2n --path /state/card[slot-number=1]/equipped-type
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    imm4-sfp+4-sfp+

Check IXR-R6 standby CPM slot is set
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} inspect clab-${lab-name}-ixr-r6-b --format '{{range .Config.Env}}{{println .}}{{end}}'
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    NOKIA_SROS_SLOT=B

Check IXR-R6 card configuration
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-ixr-r6 --path /configure/card[slot-number=1]/card-type
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    iom-ixr-r6

Check IXR-R6 MDA configuration
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-ixr-r6 --path /configure/card[slot-number=1]/mda[mda-slot=1]/mda-type
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    m6-10g-sfp++1-100g-qsfp28

Ensure IXR-R6 CPM A is up
    Wait Until Keyword Succeeds    2 minutes    10 seconds    Check IXR-R6 CPM state    A

Ensure IXR-R6 CPM B is up
    Wait Until Keyword Succeeds    3 minutes    10 seconds    Check IXR-R6 CPM state    B


Check SR-1s equipped card
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-sr-1s --path /state/card[slot-number=1]/equipped-type
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    xcm-1s

Check SR-1s equipped XIOM
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-sr-1s --path /state/card[slot-number=1]/xiom[xiom-slot=x1]/equipped-type
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    iom-s-3.0t

Check SR-1s equipped XIOM MDA
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-sr-1s --path /state/card[slot-number=1]/xiom[xiom-slot=x1]/mda[mda-slot=1]/equipped-type
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    ms18-100gb-qsfp28

Ensure SR-1s XIOM MDA is up
    Wait Until Keyword Succeeds    2 minutes    10 seconds    Check SR-1s XIOM MDA state

*** Keywords ***
Check IXR-R6 CPM state
    [Arguments]    ${slot}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-ixr-r6 --path /state/cpm[cpm-slot=${slot}]/hardware-data/oper-state
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    in-service

Check SR-1s XIOM MDA state
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    sudo ${runtime} run --network host --rm ${gnmic_image} get ${gnmic_flags} --address clab-${lab-name}-sr-1s --path /state/card[slot-number=1]/xiom[xiom-slot=x1]/mda[mda-slot=1]/hardware-data/oper-state
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    in-service
