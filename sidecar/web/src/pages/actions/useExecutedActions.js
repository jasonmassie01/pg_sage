import { useAPI, withTimeRange } from '../../hooks/useAPI'
import { useLiveRefetch } from '../../hooks/useLiveEvents'
import { useCursorPages } from '../../lib/listPaging'
import { isFocusedAction } from './actionFocus'
import { actionRowKey } from './actionFormat'
import { awaitingReview, inProgress } from './workflow'

// A link may point outside the time window or the first page. The detail
// endpoint returns a log row with no database name, scoped by the URL.
function useRecord({ database, actionFocus, dbParam, list, paging, scoped }) {
  const matches = row => isFocusedAction(row, actionFocus, database) && scoped(row)
  const loaded = actionFocus && dbParam ? paging.rows.find(matches) : null
  const lookup = Boolean(actionFocus && dbParam && !loaded && !list.loading)
  const detail = useAPI(lookup ? `/api/v1/actions/${actionFocus}${dbParam}` : null)
  useLiveRefetch(['actions'], lookup ? detail.refetch : null, { database })
  if (!lookup) return { query: list, focusRow: loaded }
  const focusRow = matches(detail.data)
    ? { ...detail.data, database_name: database } : null
  return { query: detail, focusRow }
}

// The ledger splits records between In progress and History. A focused
// record has no next page and is independent of the selected time range.
export function useExecutedActions({ database, range, dbParam, scoped, actionFocus }) {
  const actionsURL = withTimeRange(`/api/v1/actions${dbParam}`, range)
  const list = useAPI(actionsURL)
  const paging = useCursorPages(list.data, actionsURL, 'actions', { idOf: actionRowKey })
  useLiveRefetch(['actions'], list.refetch, { database })
  const { query, focusRow } = useRecord({ database, actionFocus, dbParam, list, paging, scoped })
  const ledger = actionFocus ? [focusRow].filter(Boolean) : paging.rows.filter(scoped)
  return {
    query,
    paging: actionFocus ? { focused: true, hasMore: false } : paging,
    focusRow,
    progressRows: ledger.filter(inProgress),
    historyRows: ledger.filter(r => !inProgress(r) && !awaitingReview(r)),
  }
}
