*** Settings ***
Documentation       The deploy summary and inspect list one logical node per topology node,
...                 while inspect --containers and --details list every container of the lab.

Resource            ../inspect-views.robot
Resource            ../srsim.robot

Suite Teardown      Destroy Lab


*** Variables ***
${lab-name}         srsim-inspect-views
${topo}             ${CURDIR}/15-inspect-views.clab.yml
${runtime}          docker
${logical}          linux sr-a
${all}              linux sr-1 sr-a sr-b sr-netns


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
    Logical Node Should Carry Holder Address    sr-a    sr-netns
