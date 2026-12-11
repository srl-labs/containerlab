*** Settings ***
Documentation       The deploy summary and inspect list one logical node per topology node,
...                 while inspect --containers and --details list every container of the lab.

Resource            ../inspect-views.robot

Suite Teardown      Destroy Lab


*** Variables ***
${lab-name}         02-05-inspect-views
${topo}             ${CURDIR}/05-inspect-views.clab.yml
${runtime}          docker
${logical}          linux srl
${all}              linux srl srl-netns


*** Test Cases ***
Deploy ${lab-name} lab
    Deploy Lab Keeping Summary

Lab runs the netns holder next to the nodes
    Lab Should Run    ${all}

Deploy summary lists logical nodes
    Deploy Summary Should List    ${logical}

Inspect lists logical nodes
    Inspect Should List    ${logical}

Inspect with containers flag lists every container
    Inspect Should List    ${all}    --containers

Inspect with details flag lists every container
    Inspect Details Should List    ${all}

Logical SR Linux node carries the holder management address
    Logical Node Should Carry Holder Address    srl    srl-netns

Inspect shows the network namespace of the SR Linux node
    Inspect Should Show Netns    srl    srl-netns

Inspect shows the network namespace only with the wide flag
    Inspect Should Not Show Netns Without Wide Flag
