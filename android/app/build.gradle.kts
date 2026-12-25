plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.compose)
}

android {
    namespace = "app.waffle.android"
    compileSdk {
        version = release(37) { minorApiLevel = 2 }
    }

    defaultConfig {
        applicationId = "app.waffle.android"
        minSdk = 29
        targetSdk = 36
        versionCode = 1
        versionName = "0.1.0"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    sourceSets {
        // The demo clips are sample data owned by the repo, not app code: the
        // fixtures folder becomes an assets root so they are read straight from
        // the APK instead of being copied into the source tree
        // (design/ui-build.md). They land at the asset root ("anna.mp4").
        getByName("main").assets.srcDir(rootProject.file("../fixtures/videos/demo"))
        // The encrypted demo waffle (record.json plus one sealed file per blob)
        // is mounted the same way, at "record.json" and "blobs/<cid>". Only the
        // sealed fixture ships; the app decrypts into memory at play time
        // (spec/media.md, the spike).
        getByName("main").assets.srcDir(rootProject.file("../fixtures/media/demo-encrypted"))
    }

    buildTypes {
        // Debug builds can be pointed at a local AT Protocol test network
        // ("Snowglobe") whose TLS chains to a private CA. The CA is not
        // committed: it is read at build time from the file named by
        // WAFFLE_DEV_CA (an environment variable or -P property), and a build
        // without it leaves the dev network off (docs/dev-snowglobe.md).
        // Release builds never get the field, so no proxy and no extra trust
        // root can reach ship code (spec/oauth.md §4).
        getByName("debug") {
            buildConfigField("String", "DEV_NETWORK_CA_PEM", devNetworkCA())
        }
        // R8 makes the shipped app faster, not just smaller: it inlines and
        // merges classes, so less dex is loaded and verified at launch. The core
        // AAR brings its own keep rules for the gomobile bindings, which JNI
        // reaches by name (proguard.txt in waffle-core.aar).
        getByName("release") {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"))
        }
    }
}

// devNetworkCA returns the PEM bundle a debug build bakes in for the local test
// network, as a Java string literal, or "" when nothing names one. The file is
// read here rather than shipped in the repo, so the same checkout works on any
// machine and the CA never becomes a source file someone might copy into a
// release resource.
fun devNetworkCA(): String {
    val path = System.getenv("WAFFLE_DEV_CA") ?: (project.findProperty("WAFFLE_DEV_CA") as String?)
    if (path.isNullOrBlank()) return "\"\""
    val file = project.file(path)
    if (!file.isFile) {
        logger.lifecycle("waffle: WAFFLE_DEV_CA=$path is not a file, so the dev network stays off")
        return "\"\""
    }
    val pem = file.readText().trim()
    return pem
        .replace("\\", "\\\\")
        .replace("\"", "\\\"")
        .replace("\n", "\\n")
        .let { "\"$it\"" }
}

dependencies {
    implementation(files("libs/waffle-core.aar"))
    implementation(platform(libs.androidx.compose.bom))
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.compose.material3)
    implementation(libs.androidx.compose.material.icons.core)
    implementation(libs.androidx.compose.ui)
    implementation(libs.androidx.compose.ui.tooling.preview)
    implementation(libs.androidx.browser)
    implementation(libs.androidx.lifecycle.viewmodel.compose)
    implementation(libs.androidx.navigation.compose)
    implementation(libs.androidx.media3.exoplayer)
    implementation(libs.androidx.media3.exoplayer.hls)
    implementation(libs.androidx.media3.muxer)
    implementation(libs.androidx.media3.ui.compose)
    implementation(libs.androidx.work.runtime.ktx)
    implementation(libs.androidx.camera.core)
    implementation(libs.androidx.camera.camera2)
    implementation(libs.androidx.camera.lifecycle)
    implementation(libs.androidx.camera.video)
    implementation(libs.androidx.camera.view)
    debugImplementation(libs.androidx.compose.ui.tooling)
    testImplementation(libs.junit)
    testImplementation(libs.org.json)
    androidTestImplementation(platform(libs.androidx.compose.bom))
    androidTestImplementation(libs.androidx.test.runner)
    androidTestImplementation(libs.androidx.test.ext.junit)
    androidTestImplementation(libs.androidx.compose.ui.test.junit4)
    debugImplementation(libs.androidx.compose.ui.test.manifest)
}
