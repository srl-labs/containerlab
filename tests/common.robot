*** Settings ***
Library     Process


*** Variables ***
${CLAB_BIN}     containerlab


*** Keywords ***
Run Checked Pipeline
    [Documentation]    Runs a shell pipeline that fails when any of its commands fails.
    [Arguments]    ${command}
    ${result} =    Process.Run Process    bash    -o    pipefail    -c    ${command}
    Log    ${result.stdout}
    Log    ${result.stderr}
    Should Be Equal As Integers    ${result.rc}    0    ${result.stderr}
    RETURN    ${result.rc}    ${result.stdout}
