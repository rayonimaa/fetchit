import java.util.Properties
import org.jetbrains.kotlin.gradle.dsl.JvmTarget

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

val keystorePropsFile = rootProject.file("keystore/keystore.properties")
val keystoreProps = Properties()
if (keystorePropsFile.exists()) {
    keystorePropsFile.inputStream().use { keystoreProps.load(it) }
}

val versionProp = (project.findProperty("fetchitVersionName") as String?)?.trim().orEmpty()
val appVersionName = if (versionProp.isNotEmpty()) versionProp else "1.3.0"
val codeProp = (project.findProperty("fetchitVersionCode") as String?)?.toIntOrNull() ?: 1

android {
    namespace = "io.fetchit.android"
    compileSdk = 35
    buildToolsVersion = "35.0.0"

    defaultConfig {
        applicationId = "io.fetchit.android"
        minSdk = 21
        targetSdk = 35
        versionCode = codeProp
        versionName = appVersionName
        vectorDrawables.useSupportLibrary = true
    }

    buildFeatures {
        viewBinding = true
        buildConfig = true
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    packaging {
        jniLibs {
            useLegacyPackaging = true
        }
    }

    splits {
        abi {
            isEnable = true
            reset()
            include("arm64-v8a", "armeabi-v7a", "x86_64", "x86")
            isUniversalApk = true
        }
    }

    signingConfigs {
        getByName("debug") {
            enableV1Signing = true
            enableV2Signing = true
            enableV3Signing = true
        }

        val envKs = System.getenv("FETCHIT_KEYSTORE")
        val propKs = keystoreProps.getProperty("storeFile")
        val ksPath = envKs?.takeIf { it.isNotBlank() } ?: propKs
        val ksFile = if (!ksPath.isNullOrBlank()) {
            listOf(
                file(ksPath),
                keystorePropsFile.parentFile.resolve(ksPath),
                rootProject.file(ksPath)
            ).firstOrNull { it.exists() } ?: rootProject.file("keystore/release.jks")
        } else {
            rootProject.file("keystore/release.jks")
        }

        if (ksFile.exists()) {
            create("release") {
                storeFile = ksFile
                storePassword = System.getenv("FETCHIT_KEYSTORE_PASS")
                    ?: keystoreProps.getProperty("storePassword")
                    ?: "fetchit-android"
                keyAlias = System.getenv("FETCHIT_KEY_ALIAS")
                    ?: keystoreProps.getProperty("keyAlias")
                    ?: "fetchit"
                keyPassword = System.getenv("FETCHIT_KEY_PASS")
                    ?: keystoreProps.getProperty("keyPassword")
                    ?: "fetchit-android"
                enableV1Signing = true
                enableV2Signing = true
                enableV3Signing = true
            }
        }
    }

    buildTypes {
        getByName("debug") {
            signingConfig = signingConfigs.getByName("debug")
        }
        getByName("release") {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro"
            )
            signingConfig = signingConfigs.findByName("release") ?: signingConfigs.getByName("debug")
        }
    }
}

kotlin {
    compilerOptions {
        jvmTarget.set(JvmTarget.JVM_17)
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("androidx.appcompat:appcompat:1.6.1")
    implementation("androidx.activity:activity-ktx:1.8.1")
    implementation("androidx.recyclerview:recyclerview:1.3.2")
    implementation("com.google.android.material:material:1.12.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.9.0")
    testImplementation("junit:junit:4.13.2")
}
