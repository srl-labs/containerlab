*** Settings ***
Library             OperatingSystem
Library             String
Library             DateTime
Resource            ../common.robot

Suite Teardown      Run Keyword    Teardown


*** Variables ***
${lab-name}                 internal-ca-ecdsa
${topo}                     ${CURDIR}/10-${lab-name}.clab.yml
${ec-keysize}               256
${ec-keysize-384}           384

# cert files
${ca-cert-key}              ${CURDIR}/clab-${lab-name}/.tls/ca/ca.key
${ca-cert-file}             ${CURDIR}/clab-${lab-name}/.tls/ca/ca.pem
${e1-key}                   ${CURDIR}/clab-${lab-name}/.tls/e1/e1.key
${e1-cert}                  ${CURDIR}/clab-${lab-name}/.tls/e1/e1.pem
${e2-key}                   ${CURDIR}/clab-${lab-name}/.tls/e2/e2.key
${e2-cert}                  ${CURDIR}/clab-${lab-name}/.tls/e2/e2.pem
${r1-key}                   ${CURDIR}/clab-${lab-name}/.tls/r1/r1.key
${r1-cert}                  ${CURDIR}/clab-${lab-name}/.tls/r1/r1.pem


*** Test Cases ***
Deploy ${lab-name} lab
    [Documentation]    A lab whose CA and node certificates are all ECDSA, plus a
    ...    node without a key algorithm that must keep the RSA default.
    Log    ${CURDIR}
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} --runtime ${runtime} deploy -t ${topo}
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Set Suite Variable    ${deploy-output}    ${output}

Review Root Certificate
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${ca-cert-file} -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Issuer: C = US, L = , O = containerlab, OU = , CN = ${lab-name} lab CA
    Should Contain    ${output}    Signature Algorithm: ecdsa-with-SHA256
    Should Contain    ${output}    Public Key Algorithm: id-ecPublicKey
    Should Contain    ${output}    Public-Key: (${ec-keysize} bit)

Node certificates should exist
    File Should Exist    ${e1-cert}
    File Should Exist    ${e1-key}
    File Should Exist    ${e2-cert}
    File Should Exist    ${e2-key}
    File Should Exist    ${r1-cert}
    File Should Exist    ${r1-key}

Review ECDSA P-256 node certificate
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${e1-cert} -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    CN = e1.${lab-name}.io
    Should Contain    ${output}    Signature Algorithm: ecdsa-with-SHA256
    Should Contain    ${output}    Public Key Algorithm: id-ecPublicKey
    Should Contain    ${output}    Public-Key: (${ec-keysize} bit)
    # RFC 8813 forbids keyEncipherment for elliptic curve keys
    Should Not Contain    ${output}    Key Encipherment

Review ECDSA P-384 node certificate
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${e2-cert} -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Public Key Algorithm: id-ecPublicKey
    Should Contain    ${output}    Public-Key: (${ec-keysize-384} bit)

Node without a key algorithm keeps RSA
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${r1-cert} -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Public Key Algorithm: rsaEncryption
    Should Contain    ${output}    Public-Key: (2048 bit)
    Should Contain    ${output}    Digital Signature, Key Encipherment

Verify node certs with the ECDSA CA Cert
    FOR    ${node}    IN    e1    e2    r1
        ${rc}    ${output} =    Run And Return Rc And Output
        ...    openssl verify -CAfile ${ca-cert-file} ${CURDIR}/clab-${lab-name}/.tls/${node}/${node}.pem
        Log    ${output}
        Should Be Equal As Integers    ${rc}    0
    END

Verify CA Certificate Validity
    ${rc}    ${certificate_output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${ca-cert-file} -text
    Check Certificate Validity Duration    ${certificate_output}    5 hours


*** Keywords ***
Teardown
    Run    ${CLAB_BIN} --runtime ${runtime} destroy -t ${topo} --cleanup

Get Certificate Date
    [Arguments]    ${certificate_output}    ${type}
    ${date} =    Get Regexp Matches
    ...    ${certificate_output}
    ...    Not ${type}\\W*: (\\w{3}\\W+\\d{1,2} \\d{2}:\\d{2}:\\d{2} \\d{4} \\w{3})
    ...    1
    RETURN    ${date}[0]

Check Certificate Validity Duration
    [Arguments]    ${certificate_output}    ${expected_duration}
    ${not_before} =    Get Certificate Date    ${certificate_output}    Before
    ${not_after} =    Get Certificate Date    ${certificate_output}    After

    ${time_difference} =    Subtract Date From Date
    ...    ${not_after}
    ...    ${not_before}
    ...    date1_format=%b %d %H:%M:%S %Y %Z
    ...    date2_format=%b %d %H:%M:%S %Y %Z

    ${verbose_time_difference} =    Convert Time    ${time_difference}    verbose
    ${expected_verbose_time_difference} =    Convert Time    ${expected_duration}    verbose

    Should Be Equal    ${verbose_time_difference}    ${expected_verbose_time_difference}
