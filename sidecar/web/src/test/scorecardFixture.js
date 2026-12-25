import golden from '../../../internal/api/testdata/review_scorecard.golden.json'

// The handler's golden replaces every run and gate ID with the same marker.
// Give each row a real identity before simulating a browser response.
export function scorecardFixture() {
  const data = structuredClone(golden)
  data.scorecard.per_review.forEach(({ run }, i) => { run.id = i + 1 })
  data.gate.forEach((row, i) => { row.id = i + 7 })
  return data
}
