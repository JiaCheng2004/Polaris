# Release runbook

A signed tag starts a release. The workflow `.github/workflows/release.yml` tests the
tagged commit and publishes:

- archives with the program for Linux, macOS, and Windows, with lists of their contents
  (SBOMs in the formats SPDX and CycloneDX);
- the container image `ghcr.io/jiacheng2004/polaris` for `linux/amd64` and `linux/arm64`;
- the TypeScript client `@jiacheng2004/polaris` on npm.

The Go client needs nothing more than the tag.

No passwords or tokens are stored for this. The workflow proves its identity to npm and to
the signature service Sigstore.

## Before the first release

Do this once.

### npm

You need an account with two-factor authentication that owns the scope `jiacheng2004`:
either this is its user name, or it has a free
[organization](https://docs.npmjs.com/creating-an-organization) of this name.

npm lets a workflow publish only packages that exist already. Create the package with an
empty version:

```bash
cd "$(mktemp -d)"
echo '{"name": "@jiacheng2004/polaris", "version": "0.0.0", "license": "Apache-2.0"}' >package.json
npm login
npm publish --access public
```

npm [scans every new version](https://blog.github.com/changelog/2026-07-28-npm-publish-time-malware-scanning-and-dual-use-metadata/)
before anybody can see it. Wait until `npm view @jiacheng2004/polaris` finds the package before
you push the tag, or the release stops at its first job.

Then allow the workflow to publish it. This needs npm 11.15 or later:

```bash
npx npm@latest trust github @jiacheng2004/polaris --repo JiaCheng2004/Polaris \
  --file release.yml --env release --allow-publish
```

> [!WARNING]
> Do this **at most two days before the release**. npm drops a new permission that is not
> used within that time.

### GitHub

- **Environment `release`**, only for tags `v*`, with a required reviewer. GitHub asks for
  an approval before each of the four jobs that publish something. Do not prevent
  self-reviews as long as there is only one maintainer.
- **Tags `v*`:** a ruleset that lets only maintainers create them, and nobody change or
  delete them.
- **Releases:** switch on immutable releases.
- **Branch `main`:** changes only through pull requests, with a review by a code owner. The
  jobs of the workflows CI, CodeQL, and Dependency Review have to pass. No force pushes.
- **Actions:** read-only permissions by default. The workflows ask for what they need.
- **Pages:** GitHub Actions as the source, for the documentation.
- **Private vulnerability reporting** and **Discussions**, which
  [`SECURITY.md`](https://github.com/JiaCheng2004/Polaris/blob/main/SECURITY.md) and
  [`SUPPORT.md`](https://github.com/JiaCheng2004/Polaris/blob/main/SUPPORT.md) refer to.
- **Your account** needs the key with which you sign tags, so that GitHub can verify them.

> [!IMPORTANT]
> GitHub makes the package of a new image private. Therefore the last job of the first release
> stops. Make the package public in its settings, which cannot be undone, and run the failed
> job again.

## Prepare a release

1. Choose the version. Before 1.0, a breaking change needs a new minor version.
2. Write this version into `package.json` and `package-lock.json` of `sdk/typescript` and
   `web/console`, into both contracts in `spec`, and into the commands of `README.md` and
   `README.zh-CN.md` that install Polaris. A test compares them.
3. Give the section `Unreleased` of `CHANGELOG.md` the version and the date as its title. It
   becomes the text of the release. It has to say what breaks, how to migrate, and whether
   the earlier version may keep running while the database is migrated.
4. Run the [live checks](./PROVIDER_VALIDATION.md) with your credentials, and record the
   evidence. For functions without evidence from any provider, say so in the
   [project status](./PROJECT_STATUS.md) and in the changelog.
5. Run the [load checks](./LOAD_TESTING.md) if the way of a request has changed.
6. Run `make verify` in a fresh clone, merge the changes into `main`, and wait until its
   workflows have passed.

Applied migrations never change. A correction is a new migration.

## Publish

```bash
git switch main
git pull --ff-only
git tag --sign v0.1.0 --message "Polaris v0.1.0"
git push origin v0.1.0
```

A version with a suffix, such as `v0.2.0-rc.1`, is marked as a pre-release and gets the npm
tag `next`. A correction for an older version is not offered as the latest one.

```mermaid
flowchart LR
    tag["Signed tag<br/>v0.1.0"] --> identity["Validate the<br/>identity"]
    identity --> gate["Complete<br/>release gate"]
    identity --> sdk["Build the<br/>SDK package"]
    gate --> draft["Draft with<br/>archives"]
    sdk --> draft
    draft --> image["Image<br/>on GHCR"] --> npm["SDK<br/>on npm"] --> release["Release<br/>on GitHub"]
```

| Job | What it does |
| --- | --- |
| Validate release identity | refuses a tag without a valid signature, a commit that is not on `main`, a version that disagrees with the files, and a version that is out already |
| Complete release gate | `make verify` |
| Build the SDK package | tests and packs the TypeScript client |
| Stage the signed draft | builds the archives and SBOMs, signs their checksums, uploads them as a draft, and checks the draft as [users do](#verify-a-release) |
| Publish the image | builds and uploads the image without a tag, scans and signs it, checks it as users do, and only then gives it the tags `0.1.0` and `sha-<commit>` |
| Publish the SDK | publishes the package on npm, and waits up to 40 minutes until npm has scanned it and shows it |
| Publish the release | turns the draft into the release |

**If a job fails for a reason outside the source,** run the failed jobs again. Every job
recognizes what an earlier run has completed. For the SDK, wait until npm shows the version: as
long as npm scans it, it looks as if it had never been published.

**If the source has to change, release a new version.**

> [!CAUTION]
> Never move a tag, and never use it again: the module proxy of Go keeps the first contents
> forever.

Afterwards, follow the next section on another computer, start the image, and install both
clients in an empty project.

## Verify a release

You need [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) and the
[command line of GitHub](https://cli.github.com/). In an empty directory:

```bash
version=v0.1.0
repo=JiaCheng2004/Polaris
signer="https://github.com/$repo/.github/workflows/release.yml@refs/tags/$version"
issuer=https://token.actions.githubusercontent.com

gh release download "$version" --repo "$repo"
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "$signer" --certificate-oidc-issuer "$issuer"
sha256sum --check checksums.txt # on macOS: shasum -a 256 --check checksums.txt
```

If all three succeed, the files are those that the release workflow of this repository has
built from this tag. The checksums cover every archive, every SBOM, and the package of the
TypeScript client.

The same for the image:

```bash
image="ghcr.io/jiacheng2004/polaris:${version#v}"
cosign verify "$image" --certificate-identity "$signer" --certificate-oidc-issuer "$issuer"
gh attestation verify "oci://$image" --repo "$repo" --source-ref "refs/tags/$version"
```

The text of the release names the digest of the image. Use it in your deployment, as in
`ghcr.io/jiacheng2004/polaris@sha256:…`. There is no tag `latest`.

For the clients, `npm audit signatures` checks the installed package, and Go checks every
module by itself.

You can also build the archives yourself. The result has the same checksums:

```bash
git clone --branch "$version" "https://github.com/$repo.git" && cd Polaris
./scripts/tool.sh goreleaser release --clean --skip=publish,sign,sbom
grep -F "$(shasum -a 256 dist/*.tar.gz dist/*.zip | cut -d' ' -f1)" ../checksums.txt
```

## Withdraw a release

A release cannot be changed any more. Publish a corrected version first, and then:

- mark the bad one on npm: `npm deprecate @jiacheng2004/polaris@0.1.0 "Use 0.1.1, because …"`;
- add `retract v0.1.0 // reason` to `go.mod` in the corrected version;
- put a warning at the top of its text on GitHub;
- publish a security advisory if it has a vulnerability.

If a credential has leaked, revoke it before anything else.

## Upgrade an installation

[Database](./CONFIGURATION.md#database) describes backups, migrations, and the way back.
