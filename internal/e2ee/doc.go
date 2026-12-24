// Package e2ee holds the cryptography of end-to-end encrypted accounts: keys, the signed key log, object envelopes,
// signed manifests and device approval. It does no I/O and knows nothing about the server or the database.
//
// Trust model: the server stores everything this package produces except private keys, and is not trusted. It can
// withhold data; it must not be able to read objects, add a device, or serve altered or older data unnoticed.
//
//   - The account key is shown to the user once. It derives the recovery keys, never an object key directly.
//   - Every device has its own sealing and signing keys. They never leave the device.
//   - Each epoch has a random key that encrypts objects. Removing a device or replacing the account key starts a new
//     epoch, whose key the removed party never receives.
//   - The key log is the only source of membership. Each entry is signed by a member of the state before it, or by the
//     recovery key. An entry that introduces a recovery key is signed by that key too, so a device that holds only the
//     account key cannot be handed a log that somebody else made up.
//   - The manifest lists the objects of the account and is signed by a member of the current epoch.
//
// Known limits: a removed device, or the holder of a replaced account key, that also sees the server's data can test
// guesses of object ids, although not read contents. A device that only has the typed account key cannot tell that the
// log it is shown is not the latest. See State.MatchesAccountKey.
//
// Every format starts with a magic value and a suite byte. All decoders accept only the exact bytes the encoder writes.
package e2ee
