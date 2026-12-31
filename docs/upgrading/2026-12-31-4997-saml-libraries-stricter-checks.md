# SAML sign-in: updated SAML libraries check responses more strictly (#4997)

**What changes.** elitea-main moves to gosaml2 0.13.0 and goxmldsig 1.6.2, the
libraries that read SAML responses and check their signatures. They bound the
work done on a hostile document and check a response more strictly. Messages
that were accepted before can now be refused:

- An assertion that is encrypted with AES-CBC is refused when the SAML
  Response around it is not signed (only the assertion is). This is the
  default of some identity providers when the assertion is encrypted (for
  example AD FS and Microsoft Entra ID token encryption).
- An assertion whose key is wrapped with RSA PKCS#1 v1.5 (`rsa-1_5`) is
  refused. RSA-OAEP still works.
- An assertion with no `AudienceRestriction` at all is refused, because the
  library now reports it as "not in audience" and sign-in already refuses on
  that report.
- An assertion whose `SubjectConfirmationData` has a `NotBefore` in the
  future (beyond the allowed clock skew) is refused.
- A document with very many namespace declarations or attributes is refused.
  Real SAML documents are far below the limits.

**Who is affected.** Only installations that use SAML sign-in. Encrypted
assertions can only be read where the provider has "sign authentication
requests" turned on, because the same key pair decrypts them. Providers with
unencrypted assertions are affected only by the audience, `NotBefore` and size
checks.

**What to do.** Before upgrading, check each SAML provider: sign the whole
Response as well as the assertion (AD FS: `-SamlResponseSignature
MessageAndAssertion`; Entra ID: "Sign SAML response and assertion"), or use
AES-GCM, and make sure the assertion names this deployment as its audience.
After upgrading, try one sign-in per provider. A refused sign-in is written to the
elitea-main log as "SAML: the assertion was refused", with the reason.
