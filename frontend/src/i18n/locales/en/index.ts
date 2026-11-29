import adminAccessKeys from './adminAccessKeys'
import mcp from './mcp'
import landing from './landing'
import common from './common'
import dashboard from './dashboard'
import channelMonitorV2 from './channelMonitorV2'
import batchImage from './batchImage'
import leaderboard from './leaderboard'
import community from './community'
import admin from './admin'
import groupRealtime from './groupRealtime'
import misc from './misc'

export default {
  adminAccessKeys,
  mcp,
  ...landing,
  ...common,
  ...dashboard,
  ...channelMonitorV2,
  ...batchImage,
  ...leaderboard,
  ...community,
  admin,
  ...groupRealtime,
  ...misc,
}
