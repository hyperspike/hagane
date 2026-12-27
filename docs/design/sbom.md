# SBOM export (roadmap #14)

A buyer asks for an SBOM of what they build, and the CRA will ask for one of what's shipped (see `research/enterprise.md`). Hagane already knows a repository's dependencies: the code graph turns every manifest and lockfile into `dependency` nodes, with the versions they pin, their checksums and which depends on which (`codeboard/decisions/package-manifests.md`). The advisories read them already (`codeboard/decisions/dependency-advisories.md`). An SBOM is the same nodes in a standard format.

## Decisions

1. **One read, two formats.** `GET /repos/{owner}/{repo}/graph/sbom?ref=&format=` returns CycloneDX 1.6 JSON (`cyclonedx`, the default) or SPDX 2.3 JSON (`spdx`). These are the two formats the CRA's guidance, GitHub and GitLab use. It's an attachment, `<repo>-<commit>.cdx.json` or `.spdx.json`, of type `application/vnd.cyclonedx+json` or `application/spdx+json`, with an ETag.
2. **Who.** Anyone who reads the code (`repo.contents.read`), agents included: the SBOM says no more than the manifests do. It's a read, so not audited.
3. **What's in it.** One component per dependency version the graph knows: a Go module's required versions, otherwise the versions lockfiles pin, otherwise versions the code's uses name, otherwise an exact declared version, as the advisories choose them. A dependency with no version known is listed without one. Each has:
   - its package URL (`pkg:golang`, `pkg:cargo`, `pkg:npm`, `pkg:pypi`, `pkg:maven`, `pkg:nuget`);
   - its lockfile's checksum, where that is a file hash: Cargo's SHA-256, pip's and uv's `sha256:`, npm's SRI, NuGet's SHA-512. Go's `h1:` hashes a module's tree, not a file, so it's left out;
   - a scope: `excluded` when only BOMs and Maven parents name it (they ship no code), `optional` when it's only for development or the build, else `required`; SPDX says `DEV_DEPENDENCY_OF` for the optional ones;
   - Hagane's own facts as CycloneDX properties (`hagane:direct`, `hagane:scope`, `hagane:registry`, `hagane:version-source`), and as a comment in SPDX.
4. **The graph of dependencies.** The repository, at the graph's commit, is the root and depends on its direct dependencies. A dependency depends on what the lockfile says it does. The graph knows that per dependency, not per version, so when one is at two versions, each version depends on each version of the other. That over-states, and never misses an edge.
5. **Deterministic.** The same graph gives the same bytes: components are sorted by package URL, the timestamp is the graph's build time, and the document's id is a UUID derived from the repo, commit and format.
6. **VEX is a read of its own.** `GET /repos/{owner}/{repo}/graph/vex?ref=&format=` returns the advisories' matches (`listGraphAdvisories`, at most 500, worst first) with their reachability. It is either CycloneDX 1.6 (`cyclonedx`, the default: the SBOM above with its `vulnerabilities`) or OpenVEX 0.2.0 (`openvex`: one statement per advisory and dependency version, with the repository at the graph's commit as the product and the dependency's package URL as the subcomponent).
   - **Why not an option on the SBOM read.** It needs `repo.findings.read`, as the advisories do. Only an operation of its own carries that permission in its metadata, so agents' trust boundary treats it as a secret read, as it does findings. The SBOM read stays anyone-who-reads-the-code's and unaudited. VEX is audited as the advisories are, `graph.dependency.requested`, when a match asks for dependency code Hagane lacks.
   - **Only reachable is exploitable.** A `reachable` match is `exploitable` (OpenVEX `affected`, with the upgrade as its action). Every other match is `in_triage` (`under_investigation`), never `not_affected`. Reachability reads only the dependency code Hagane has fetched, so "nothing reaches it" can be a gap in what it read. Scanners that read a VEX hide what it says is not affected. The analysis's detail says the level and why the match went no further, for a person to decide.
   - Ratings are OSV's severity word plus each CVSS vector. References are the aliases (CVE to NVD, GHSA to GitHub). The recommendation is the first fixed version. The serial differs from the plain SBOM's, and the output is as deterministic as the SBOM's.
7. **Licences are what versions declare** (codeboard 00072). The reference worker reads them from the archive it fetches anyway for the dependency graphs, so knowing them sends nothing more to a registry. That is the same opt-in (`fetch_dependencies`) and the same private-module rules. Each archive gives its own:
   - Cargo.toml's `license` (`MIT/Apache-2.0` read as `OR`);
   - package.json's `license`, or the old `{"type"}` and `licenses` list;
   - a wheel's or sdist's `License-Expression`, else its OSI classifiers, else a `License` field that is SPDX itself;
   - a nuspec's `<license type="expression">`;
   - a POM's `<licenses>` by name (a licence only a parent POM states isn't known);
   - for Go, which declares none, the licence files at the module's root, classified by phrases of their text. A file of more than one licence, or a licence with terms added, is not recognised, rather than mistaken for the plain one. Two files are `AND`.

   Each is checked as an SPDX expression of ids known here, with deprecated ids (`GPL-2.0+`) mapped to current ones. Anything else, a name like `BSD` or `SEE LICENSE IN`, is not known. It is stored on `reference_fetches.licence` and read by `cb_dependency_licences`. CycloneDX gives it as `licenses` with `acknowledgement: declared`, and SPDX as `licenseDeclared`. Both say `NOASSERTION` for a version not known, including every version Hagane hasn't fetched: a repo that doesn't fetch dependencies, or a locked dependency its code doesn't use. None is ever concluded. Policy over licences ("no GPL in production dependencies") would be a query over these with the dependency nodes' `direct` and `scope`, and isn't built.
8. **Not yet.**
   - **An org's SBOMs in one go** belongs to the org export (#12).
   - **Container images:** the registry already stores SBOMs pushed as referrers. Generating them from images is the job of the build tool that made the image.

## Where it lives

- `internal/codeboard/codegraph/sbom.go`: `Dependencies` reads the branch's dependency nodes and the edges between them.
- `internal/sbom`: package URLs, checksums and the two formats, with no database.
- `internal/graphsvc/sbom.go` and `internal/server/sbom.go`: the read.
- `internal/sbom/vex.go`: the advisories as CycloneDX vulnerabilities and as OpenVEX.
- The SPA: the graph's overview page has a "Software bill of materials" box with both downloads. Those who read findings also get the two VEX downloads.
