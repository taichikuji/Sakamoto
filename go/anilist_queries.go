package main

// GraphQL documents from the pinned Python implementation; request only displayed fields.
const aniMediaSearch = `
query ($search: String!, $type: MediaType!, $perPage: Int!) {
  Page(page: 1, perPage: $perPage) {
    media(search: $search, type: $type, isAdult: false) {
      ...MediaFields
    }
  }
}

fragment MediaFields on Media {
  title { romaji english native }
  siteUrl
  description(asHtml: false)
  coverImage { large }
  bannerImage
  format
  status
  episodes
  chapters
  volumes
  averageScore
  genres
}
`

const aniCharacterSearch = `
query ($search: String!, $perPage: Int!) {
  Page(page: 1, perPage: $perPage) {
    characters(search: $search) {
      name { full native }
      siteUrl
      description(asHtml: false)
      image { large }
      gender
      age
      favourites
    }
  }
}
`

const aniUserSearch = `
query ($search: String!, $perPage: Int!) {
  Page(page: 1, perPage: $perPage) {
    users(search: $search) {
      name
      siteUrl
      about(asHtml: false)
      avatar { large }
      bannerImage
      createdAt
      statistics {
        anime { count episodesWatched }
        manga { count chaptersRead }
      }
    }
  }
}
`

const aniTopQuery = `
query (
  $type: MediaType!
  $perPage: Int!
  $yearStart: FuzzyDateInt
  $yearEnd: FuzzyDateInt
  $genre: String
  $season: MediaSeason
  $format: MediaFormat
) {
  Page(page: 1, perPage: $perPage) {
    media(
      type: $type
      startDate_greater: $yearStart
      startDate_lesser: $yearEnd
      genre: $genre
      season: $season
      format: $format
      isAdult: false
      sort: [SCORE_DESC]
    ) {
      ...MediaFields
    }
  }
}

fragment MediaFields on Media {
  title { romaji english native }
  siteUrl
  description(asHtml: false)
  coverImage { large }
  bannerImage
  format
  status
  episodes
  chapters
  volumes
  averageScore
  genres
}
`
