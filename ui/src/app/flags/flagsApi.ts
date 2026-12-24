import { PayloadAction, createSlice } from '@reduxjs/toolkit';
import { createApi } from '@reduxjs/toolkit/query/react';
import { SortingState } from '@tanstack/react-table';

import { segmentsApi } from '~/app/segments/segmentsApi';

import { IFlag, IFlagList } from '~/types/Flag';
import { INamespaceList } from '~/types/Namespace';
import { IResourceListResponse, IResourceResponse } from '~/types/Resource';
import { IRollout } from '~/types/Rollout';
import { IRule } from '~/types/Rule';
import { ISegment } from '~/types/Segment';

import { RootState } from '~/store';
import { baseQuery } from '~/utils/redux-rtk';
import { flagReferencedSegmentKeys } from '~/utils/segmentReferences';
import { uuid } from '~/utils/uuid';

const initialTableState: {
  sorting: SortingState;
} = {
  sorting: []
};

export const flagsTableSlice = createSlice({
  name: 'flagsTable',
  initialState: initialTableState,
  reducers: {
    setSorting: (state, action: PayloadAction<SortingState>) => {
      const newSorting = action.payload;
      state.sorting = newSorting;
    }
  }
});

export const selectSorting = (state: RootState) => state.flagsTable.sorting;
export const { setSorting } = flagsTableSlice.actions;

export const flagsApi = createApi({
  reducerPath: 'flags',
  baseQuery,
  tagTypes: ['Flag'],
  endpoints: (builder) => ({
    // get list of flags in this namespace
    listFlags: builder.query<
      IFlagList,
      { environmentKey: string; namespaceKey: string }
    >({
      query: ({ environmentKey, namespaceKey }) =>
        `/${environmentKey}/namespaces/${namespaceKey}/resources/flipt.core.Flag`,
      providesTags: (result, _error, { environmentKey, namespaceKey }) =>
        result
          ? [
              ...result.flags.map(({ key }) => ({
                type: 'Flag' as const,
                id: environmentKey + '/' + namespaceKey + '/' + key
              })),
              { type: 'Flag', id: environmentKey + '/' + namespaceKey }
            ]
          : [{ type: 'Flag', id: environmentKey + '/' + namespaceKey }],
      transformResponse: (
        response: IResourceListResponse<IFlag>
      ): IFlagList => {
        return {
          flags: response.resources.map(({ payload }) => payload)
        } as IFlagList;
      }
    }),
    // get flag in this namespace
    getFlag: builder.query<
      IFlag,
      { environmentKey: string; namespaceKey: string; flagKey: string }
    >({
      query: ({ environmentKey, namespaceKey, flagKey }) =>
        `/${environmentKey}/namespaces/${namespaceKey}/resources/flipt.core.Flag/${flagKey}`,
      providesTags: (
        _result,
        _error,
        { environmentKey, namespaceKey, flagKey }
      ) => [
        {
          type: 'Flag',
          id: environmentKey + '/' + namespaceKey + '/' + flagKey
        },
        { type: 'Flag', id: environmentKey + '/' + namespaceKey }
      ],
      transformResponse: (response: IResourceResponse<IFlag>): IFlag => {
        return {
          ...response.resource.payload,
          rollouts: response.resource.payload.rollouts?.map(
            (r: IRollout, i: number) => ({
              ...r,
              id: uuid(),
              rank: i
            })
          ),
          rules: response.resource.payload.rules?.map(
            (r: IRule, i: number) => ({
              ...r,
              id: uuid(),
              rank: i
            })
          )
        };
      }
    }),
    // create a new flag in the namespace
    createFlag: builder.mutation<
      IFlag,
      {
        environmentKey: string;
        namespaceKey: string;
        values: IFlag;
        revision?: string;
      }
    >({
      query({ environmentKey, namespaceKey, values, revision }) {
        return {
          url: `/${environmentKey}/namespaces/${namespaceKey}/resources`,
          method: 'POST',
          body: {
            key: values.key,
            revision: revision,
            payload: {
              '@type': 'flipt.core.Flag',
              ...values
            }
          }
        };
      },
      invalidatesTags: (
        _result,
        _error,
        { environmentKey, namespaceKey, values }
      ) => [
        { type: 'Flag', id: environmentKey + '/' + namespaceKey },
        {
          type: 'Flag',
          id: environmentKey + '/' + namespaceKey + '/' + values.key
        }
      ]
    }),
    // delete the flag from the namespace
    deleteFlag: builder.mutation<
      void,
      {
        environmentKey: string;
        namespaceKey: string;
        flagKey: string;
        revision: string;
      }
    >({
      query({ environmentKey, namespaceKey, flagKey, revision }) {
        return {
          url: `/${environmentKey}/namespaces/${namespaceKey}/resources/flipt.core.Flag/${flagKey}?revision=${revision}`,
          method: 'DELETE'
        };
      },
      invalidatesTags: (
        _result,
        _error,
        { environmentKey, namespaceKey, flagKey }
      ) => [
        { type: 'Flag', id: environmentKey + '/' + namespaceKey },
        {
          type: 'Flag',
          id: environmentKey + '/' + namespaceKey + '/' + flagKey
        }
      ]
    }),
    // update the flag in the namespace
    updateFlag: builder.mutation<
      IFlag,
      {
        environmentKey: string;
        namespaceKey: string;
        flagKey: string;
        values: IFlag;
        revision?: string;
      }
    >({
      query({ environmentKey, namespaceKey, flagKey, values, revision }) {
        const payload = {
          '@type': 'flipt.core.Flag',
          ...values
        };
        return {
          url: `/${environmentKey}/namespaces/${namespaceKey}/resources`,
          method: 'PUT',
          body: {
            key: flagKey,
            revision,
            payload
          }
        };
      },
      invalidatesTags: (
        _result,
        _error,
        { environmentKey, namespaceKey, flagKey }
      ) => [
        { type: 'Flag', id: environmentKey + '/' + namespaceKey },
        {
          type: 'Flag',
          id: environmentKey + '/' + namespaceKey + '/' + flagKey
        }
      ]
    }),
    // copy the flag from one namespace to another one. The flag payload
    // includes its rules and rollouts verbatim; when
    // `copyReferencedSegments` is set, segments referenced by those rules
    // and rollouts that are missing in the destination are copied first
    // (the backend rejects a flag referencing unknown segments).
    copyFlag: builder.mutation<
      void,
      {
        from: {
          environmentKey: string;
          namespaceKey: string;
          flagKey: string;
        };
        to: {
          environmentKey: string;
          namespaceKey: string;
          flagKey: string;
        };
        copyReferencedSegments?: boolean;
      }
    >({
      queryFn: async (
        { from, to, copyReferencedSegments },
        api,
        _extraOptions,
        baseQuery
      ) => {
        let resp = await baseQuery({
          url: `/${from.environmentKey}/namespaces/${from.namespaceKey}/resources/flipt.core.Flag/${from.flagKey}`,
          method: 'GET'
        });
        if (resp.error) {
          return { error: resp.error };
        }

        const res = resp.data as {
          resource: { payload: IFlag; key: string };
          revision: string;
        };

        const fetchDestinationRevision = async () => {
          const revisionResp = await baseQuery({
            url: `/${to.environmentKey}/namespaces`,
            method: 'GET'
          });
          if (revisionResp.error) {
            return { error: revisionResp.error };
          }
          return {
            revision: (revisionResp.data as INamespaceList).revision
          };
        };

        let { revision: destinationRevision, error: revisionError } =
          await fetchDestinationRevision();
        if (revisionError) {
          return { error: revisionError };
        }

        let copiedSegment = false;

        if (copyReferencedSegments) {
          const referencedSegmentKeys = flagReferencedSegmentKeys(
            res.resource.payload
          );

          if (referencedSegmentKeys.length > 0) {
            resp = await baseQuery({
              url: `/${to.environmentKey}/namespaces/${to.namespaceKey}/resources/flipt.core.Segment`,
              method: 'GET'
            });
            if (resp.error) {
              return { error: resp.error };
            }

            const existingSegmentKeys = new Set(
              (resp.data as IResourceListResponse<ISegment>).resources?.map(
                ({ key }) => key
              ) ?? []
            );

            for (const segmentKey of referencedSegmentKeys) {
              if (existingSegmentKeys.has(segmentKey)) {
                continue;
              }

              resp = await baseQuery({
                url: `/${from.environmentKey}/namespaces/${from.namespaceKey}/resources/flipt.core.Segment/${segmentKey}`,
                method: 'GET'
              });
              if (resp.error) {
                return { error: resp.error };
              }

              const segment = resp.data as {
                resource: { payload: ISegment; key: string };
                revision: string;
              };

              // Each create advances the destination revision, so refresh
              // it before the next create instead of reusing a stale one.
              if (copiedSegment) {
                const refreshed = await fetchDestinationRevision();
                if (refreshed.error) {
                  return { error: refreshed.error };
                }
                destinationRevision = refreshed.revision;
              }

              resp = await baseQuery({
                url: `/${to.environmentKey}/namespaces/${to.namespaceKey}/resources`,
                method: 'POST',
                body: {
                  key: segment.resource.key,
                  payload: segment.resource.payload,
                  revision: destinationRevision
                }
              });
              if (resp.error) {
                return { error: resp.error };
              }

              copiedSegment = true;
              existingSegmentKeys.add(segmentKey);
            }

            if (copiedSegment) {
              api.dispatch(
                segmentsApi.util.invalidateTags([
                  {
                    type: 'Segment',
                    id: to.environmentKey + '/' + to.namespaceKey
                  }
                ])
              );

              const refreshed = await fetchDestinationRevision();
              if (refreshed.error) {
                return { error: refreshed.error };
              }
              destinationRevision = refreshed.revision;
            }
          }
        }

        const data = {
          key: res.resource.key,
          payload: res.resource.payload,
          revision: destinationRevision
        };

        resp = await baseQuery({
          url: `/${to.environmentKey}/namespaces/${to.namespaceKey}/resources`,
          method: 'POST',
          body: data
        });
        if (resp.error) {
          return { error: resp.error };
        }
        return { data: undefined };
      },
      invalidatesTags: (_result, _error, { to }) => [
        { type: 'Flag', id: to.environmentKey + '/' + to.namespaceKey }
      ]
    })
  })
});

export const {
  useListFlagsQuery,
  useGetFlagQuery,
  useCreateFlagMutation,
  useDeleteFlagMutation,
  useUpdateFlagMutation,
  useCopyFlagMutation
} = flagsApi;
