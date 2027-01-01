package image

// NodeMarker is the comment line a project Dockerfile can place in its final
// stage to have the pinned Node (node, npm, npx, and nodejs) copied into the
// image there.
// It follows the docker marker mechanics: exact, final-stage-only spelling, the
// first line replaces itself with nodeMergeBlock's copy, heredoc bodies are
// read through, and an earlier-stage marker is reported as ignored. There is no
// config key to the marker and nothing for it to download, so a build behind a
// configured CA needs no variant of its own.
const NodeMarker = "# agents-sandbox:node"

// NodeDockerfile is the project Dockerfile the launcher offers to create when
// imported hooks or settings need node: the managed base with the marker.
const NodeDockerfile = managedFrom + NodeMarker + "\n"

const managedFrom = "FROM " + managedBaseRef + ":latest\n"
