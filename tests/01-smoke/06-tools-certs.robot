*** Comments ***
This test suite verifies that `tools cert` commands are working fine


*** Settings ***
Library             OperatingSystem
Library             String
Resource            ../common.robot

# ensure we remove any certs from prev runs
Suite Setup         Cleanup
Suite Teardown      Cleanup


*** Variables ***
${root-ca-dir}      /tmp/clab-tests/certs/06-ca
${node-cert-dir}    /tmp/clab-tests/certs/06-node-cert
${ec-ca-dir}        /tmp/clab-tests/certs/06-ec-ca
${ec-node-dir}      /tmp/clab-tests/certs/06-ec-node-cert


*** Test Cases ***
Create CA certificate
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} tools cert ca create --path ${root-ca-dir} --name root-ca --expiry 1m --locality CICD -d
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain
    ...    ${output}
    ...    Certificate attributes: CN=containerlab.dev, C=Internet, L=CICD, O=Containerlab, OU=Containerlab Tools, Validity period=1m
    # check the cert contents with openssl
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${root-ca-dir}/root-ca.pem -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain
    ...    ${output}
    ...    Issuer: C = Internet, L = CICD, O = Containerlab, OU = Containerlab Tools, CN = containerlab.dev

Create and sign end node certificates
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} tools cert sign --ca-cert ${root-ca-dir}/root-ca.pem --ca-key ${root-ca-dir}/root-ca.key --hosts node.io,192.168.0.1 --path ${node-cert-dir} -d
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain
    ...    ${output}
    ...    Creating and signing certificate Hosts="[node.io 192.168.0.1]" CN=containerlab.dev C=Internet L=Server O=Containerlab OU="Containerlab Tools"
    # check the cert contents with openssl
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${node-cert-dir}/cert.pem -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    DNS:node.io, IP Address:192.168.0.1

Create ECDSA CA certificate
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} tools cert ca create --path ${ec-ca-dir} --name root-ca --expiry 1m --locality CICD --key-algorithm ecdsa -d
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    # the --key-algorithm flag must select an ECDSA key, defaulting to P-256
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${ec-ca-dir}/root-ca.pem -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Signature Algorithm: ecdsa-with-SHA256
    Should Contain    ${output}    Public Key Algorithm: id-ecPublicKey
    Should Contain    ${output}    Public-Key: (256 bit)
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl pkey -in ${ec-ca-dir}/root-ca.key -noout -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Create and sign ECDSA end node certificate
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} tools cert sign --ca-cert ${ec-ca-dir}/root-ca.pem --ca-key ${ec-ca-dir}/root-ca.key --hosts node.io,192.168.0.1 --path ${ec-node-dir} --key-algorithm ecdsa -d
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl x509 -in ${ec-node-dir}/cert.pem -text
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Signature Algorithm: ecdsa-with-SHA256
    Should Contain    ${output}    Public Key Algorithm: id-ecPublicKey
    Should Contain    ${output}    Public-Key: (256 bit)
    Should Contain    ${output}    DNS:node.io, IP Address:192.168.0.1
    # RFC 8813 forbids keyEncipherment for elliptic curve keys
    Should Not Contain    ${output}    Key Encipherment
    # the ECDSA node certificate chains to the ECDSA CA
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    openssl verify -CAfile ${ec-ca-dir}/root-ca.pem ${ec-node-dir}/cert.pem
    Log    ${output}
    Should Be Equal As Integers    ${rc}    0

Reject an unsupported key algorithm
    ${rc}    ${output} =    Run And Return Rc And Output
    ...    ${CLAB_BIN} tools cert ca create --path ${ec-ca-dir} --key-algorithm dsa
    Log    ${output}
    Should Not Be Equal As Integers    ${rc}    0
    Should Contain    ${output}    Unsupported key algorithm "dsa", supported algorithms: rsa, ecdsa


*** Keywords ***
Cleanup
    Run    rm -rf ${root-ca-dir}
    Run    rm -rf ${node-cert-dir}
    Run    rm -rf ${ec-ca-dir}
    Run    rm -rf ${ec-node-dir}
