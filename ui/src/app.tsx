import { lazy, Suspense } from 'react'
import { Navigate, Route, Routes } from 'react-router'
import { AppSidebar } from '@/components/layout/app-sidebar'
import { PageTitleProvider } from '@/components/layout/page-title'
import { SiteHeader } from '@/components/layout/site-header'
import { SidebarInset, SidebarProvider } from '@/components/ui/sidebar'
import { TooltipProvider } from '@/components/ui/tooltip'
import { canAdminister, hasComponent, hasRole } from '@/lib/session'
import NotFound, { home, NoAccess } from '@/pages/not-found'
import { Skeleton } from '@/components/ui/skeleton'

// Each page loads when its route is first visited, so the charting library
// reaches the browser only with the pages that draw charts.
const AdminAccess = lazy(() => import('@/pages/admin/access'))
const AdminAudit = lazy(() => import('@/pages/admin/audit'))
const AdminNotifications = lazy(() => import('@/pages/admin/notifications'))
const AdminSettings = lazy(() => import('@/pages/admin/settings'))
const AdminSystem = lazy(() => import('@/pages/admin/system'))
const AdminTokens = lazy(() => import('@/pages/admin/tokens'))
const AdminUsers = lazy(() => import('@/pages/admin/users'))
const Device = lazy(() => import('@/pages/device'))
const GatewayBudgets = lazy(() => import('@/pages/gateway/budgets'))
const GatewayModels = lazy(() => import('@/pages/gateway/models'))
const GatewayProviders = lazy(() => import('@/pages/gateway/providers'))
const GatewayRequests = lazy(() => import('@/pages/gateway/requests'))
const GatewayUsage = lazy(() => import('@/pages/gateway/usage'))
const Findings = lazy(() => import('@/pages/findings'))
const Hotspots = lazy(() => import('@/pages/hotspots'))
const Overview = lazy(() => import('@/pages/overview'))
const RecordDetail = lazy(() => import('@/pages/record-detail'))
const Records = lazy(() => import('@/pages/records'))
const Repositories = lazy(() => import('@/pages/repos'))
const Learnings = lazy(() => import('@/pages/learnings'))
const Packages = lazy(() => import('@/pages/packages'))
const Vulnerabilities = lazy(() => import('@/pages/vulnerabilities'))
const Rules = lazy(() => import('@/pages/rules'))
const Relationships = lazy(() => import('@/pages/relationships'))
const InsightsMCP = lazy(() => import('@/pages/mcp'))
const ReviewDetail = lazy(() => import('@/pages/review-detail'))
const Reviews = lazy(() => import('@/pages/reviews'))

function Loading() {
  return (
    <div className="flex flex-col gap-6" role="status" aria-label="Loading the page">
      <div className="space-y-2">
        <Skeleton className="h-8 w-48" />
        <Skeleton className="h-4 w-80 max-w-full" />
      </div>
      <div className="bg-card overflow-hidden rounded-xl border">
        <div className="border-b p-4">
          <Skeleton className="h-4 w-full max-w-md" />
        </div>
        {Array.from({ length: 8 }, (_, i) => (
          <div key={i} className="flex items-center gap-4 border-b p-4 last:border-b-0">
            <Skeleton className="h-4 w-1/3" />
            <Skeleton className="h-4 w-1/5" />
            <Skeleton className="ml-auto h-4 w-16" />
          </div>
        ))}
      </div>
    </div>
  )
}

export function App() {
  const insights = hasComponent('insights') && hasRole('insights')
  const notary = hasComponent('notary') && hasRole('authoritative')
  const admin = canAdminister()
  // The gateway's pages are an administrator's: they manage keys, prices and caps.
  const gateway = admin && hasComponent('gateway')
  const start = home()
  return (
    <TooltipProvider>
      <SidebarProvider>
        <PageTitleProvider>
          <AppSidebar />
          <SidebarInset className="min-w-0">
            <SiteHeader />
            <main className="mx-auto flex w-full max-w-7xl flex-1 flex-col gap-6 p-4 md:p-6">
              <Suspense fallback={<Loading />}>
              <Routes>
                <Route index element={start ? <Navigate to={start} replace /> : <NoAccess />} />
                {insights && (
                  <>
                    <Route path="insights" element={<Overview />} />
                    <Route path="insights/hotspots" element={<Hotspots />} />
                    <Route path="insights/findings" element={<Findings />} />
                    <Route path="insights/reviews" element={<Reviews />} />
                    <Route path="insights/reviews/:id" element={<ReviewDetail />} />
                    <Route path="insights/repos" element={<Repositories />} />
                    <Route path="insights/learnings" element={<Learnings />} />
                    <Route path="insights/packages" element={<Packages />} />
                    <Route path="insights/vulnerabilities" element={<Vulnerabilities />} />
                    <Route path="insights/rules" element={<Rules />} />
                    <Route path="insights/relationships" element={<Relationships />} />
                    <Route path="insights/mcp" element={<InsightsMCP />} />
                  </>
                )}
                {admin && (
                  <>
                    <Route path="admin" element={<Navigate to="/admin/access" replace />} />
                    <Route path="admin/access" element={<AdminAccess />} />
                    <Route path="admin/users" element={<AdminUsers />} />
                    <Route path="admin/tokens" element={<AdminTokens />} />
                    <Route path="admin/audit" element={<AdminAudit />} />
                    <Route path="admin/notifications" element={<AdminNotifications />} />
                    <Route path="admin/settings" element={<AdminSettings />} />
                    <Route path="admin/system" element={<AdminSystem />} />
                  </>
                )}
                {gateway && (
                  <>
                    <Route path="gateway" element={<Navigate to="/gateway/providers" replace />} />
                    <Route path="gateway/providers" element={<GatewayProviders />} />
                    <Route path="gateway/models" element={<GatewayModels />} />
                    <Route path="gateway/budgets" element={<GatewayBudgets />} />
                    <Route path="gateway/requests" element={<GatewayRequests />} />
                    <Route path="gateway/usage" element={<GatewayUsage />} />
                  </>
                )}
                {hasComponent('device') && <Route path="device" element={<Device />} />}
                {notary && (
                  <>
                    <Route path="notary" element={<Records />} />
                    <Route path="notary/records/:hash" element={<RecordDetail />} />
                  </>
                )}
                <Route path="*" element={<NotFound />} />
              </Routes>
              </Suspense>
            </main>
          </SidebarInset>
        </PageTitleProvider>
      </SidebarProvider>
    </TooltipProvider>
  )
}
