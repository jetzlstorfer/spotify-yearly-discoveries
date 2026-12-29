using 'main.bicep'

param appName = 'spotify-yearly-discoveries'
param canonicalHostname = readEnvironmentVariable('CANONICAL_HOSTNAME')
param spotifyId = readEnvironmentVariable('SPOTIFY_ID')
param spotifySecret = readEnvironmentVariable('SPOTIFY_SECRET')
param sessionEncryptionKey = readEnvironmentVariable('SESSION_ENCRYPTION_KEY')
param onlyLovedSongs = bool(readEnvironmentVariable('ONLY_LOVED_SONGS', 'false'))
