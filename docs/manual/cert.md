As more and more services move to "secure by default" behavior, it becomes important to simplify the PKI/TLS infrastructure provisioning in the lab environments.  
Containerlab tries to ease the process of certificate provisioning providing the following features:

1. Automated certificate provisioning for lab nodes.
2. Simplified CLI for CA and end-node keys generation.
3. Ability to use custom/external CA.

## Automated certificate provisioning

Automated certificate provisioning is a two-stage process. First, containerlab creates a Certificate Authority (CA) and generates a certificate and key for it, storing these artifacts in a [lab directory](conf-artifacts.md) in the `.tls` directory. Then, containerlab generates a certificate and key for each node of a lab and signs it with the CA. The signed certificate and key are then installed on the node.

!!!note
    Currently, automated installation of a node certificate is implemented only for [Nokia SR Linux](kinds/srl.md).

### CA certificate

When generating CA certificate and key, containerlab can take in the following optional parameters:

* `.settings.certificate-authority.key-size` - the size of the key in bits, default is 2048
* `.settings.certificate-authority.key-algorithm` - the algorithm of the key, `rsa` (default) or `ecdsa`
* `.settings.certificate-authority.validity-duration` - the duration of the certificate. For example: `10m`, `1000h`. Max unit is hour. Default is `8760h` (1 year)

### Node certificates

The decision to generate node certificates is driven by either of the following two parameters:

1. node kind
2. `issue` boolean parameter under `node-name.certificate` section.

For SR Linux nodes the `issue` parameter is set to `true` and can't be changed. For other node kinds the `issue` parameter is set to `false` by default and can be [overridden](nodes.md#certificate) by the user.

### Key algorithms

Certificates are generated with RSA keys unless a different algorithm is requested. Both the CA and the node certificates accept a `key-algorithm` parameter, so a lab can use an ECDSA CA, ECDSA node certificates, or a mix of the two.

| `key-algorithm` | `key-size` | Key |
| --------------- | ---------- | --- |
| `rsa` (default) | key size in bits, default `2048` | RSA |
| `ecdsa` | curve size in bits: `256` (default), `384` or `521` | ECDSA P-256, P-384 or P-521 |

For ECDSA, a `key-size` of 256 selects the P-256 curve. Certificates and signatures built on it use `ecdsa-with-SHA256`, which is the `ecdsa_secp256r1_sha256` scheme TLS 1.3 clients ask for. Standards that mandate ECDSA P-256, such as BACnet/SC, need both the CA and the node certificates to use it:

```yaml
name: ecdsa-lab

settings:
  certificate-authority:
    key-algorithm: ecdsa

topology:
  nodes:
    l1:
      kind: linux
      image: alpine:3
      certificate:
        issue: true
        key-algorithm: ecdsa
```

Node certificates with an elliptic curve key carry only the `digitalSignature` key usage bit, since [RFC 8813](https://www.rfc-editor.org/rfc/rfc8813) forbids `keyEncipherment` for EC public keys. RSA node certificates keep both bits. CA certificates additionally carry `certSign`.

Certificates are reused when they already exist in the lab directory. Changing `key-algorithm`, or any other certificate parameter, of an existing lab only takes effect after the certificates in `.tls` are removed. When the CA is reused or provided externally, the requested `key-algorithm` is ignored and containerlab logs a warning about the mismatch.

Since `key-algorithm` and `key-size` are merged independently across the configuration hierarchy, changing one of them may require setting the other at the same level. For example, a node that overrides an inherited `key-size: 4096` with `key-algorithm: ecdsa` would request ECDSA with a 4096-bit curve, which is unsupported.

A node certificate can always be signed by a CA of a different algorithm: the certificate signature follows the CA key, while the key usage follows the node key.

## Simplified CLI for CA and end-node keys generation

Apart automated pipeline for certificate provisioning, containerlab exposes the following commands that can create a CA and node's cert/key:

* [`tools cert ca create`](../cmd/tools/cert/ca/create.md) - creates a Certificate Authority
* [`tools cert sign`](../cmd/tools/cert/sign.md) - creates certificate/key for a host and signs the certificate with CA

With these two commands users can easily create CA node certificates and secure the transport channel of various protocols. [This lab](https://clabs.netdevops.me/security/gnmitls/) demonstrates how with containerlab's help one can easily create certificates and configure Nokia SR OS to use it for secured gNMI communication.

## External CA

Users who require more control over the certificate generation process can use an existing external CA. Containerlab needs to be provided with the CA certificate and key. The CA certificate and key must be provided via `.settings.certificate-authority.[key]|[cert]` configuration parameters.

```yaml
name: ext-ca
settings:
  certificate-authority:
    cert: /path/to/ca.crt
    key: /path/to/ca.key
```

When using an external CA, containerlab will not generate a CA certificate and key. Instead, it will use the provided CA certificate and key to sign the node certificates.

The paths can be provided in absolute or relative form. If the path is relative, it is relative to the directory where clab file is located.

In addition to setting External CA files via `settings` section, users can also set the following environment variables:

* `CLAB_CA_CERT_FILE` - path to the CA certificate
* `CLAB_CA_KEY_FILE` - path to the CA key
